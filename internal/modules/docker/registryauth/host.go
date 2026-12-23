package registryauth

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"slices"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// Max is how many sign-ins a host keeps.
const Max = 20

// timeFormat is that of the docker module's tables, whose texts compare as
// times.
const timeFormat = "2006-01-02T15:04:05.000000000Z"

// The states of a sign-in. No row holds Unreadable.
const (
	Accepted   = "accepted"   // the registry takes it
	Unchecked  = "unchecked"  // the registry takes any password or did not say whether it looks at them, so a wrong one shows only at a pull
	Refused    = "refused"    // the registry no longer takes it, so nothing uses it
	Unreadable = "unreadable" // the agent's key does not open its password, so nothing can use it
)

// Engine is the part of the Docker Engine that asks a registry about a
// sign-in.
type Engine interface {
	CheckAuth(ctx context.Context, auth dockerapi.RegistryAuth) error
}

// Login is a host's sign-in to one registry. Every new password has a tag of
// its own. The undo of a sign-in reads one from the JSON that an earlier agent
// may have written, so its fields keep their names.
type Login struct {
	Registry, Username, Password, Tag, State string

	SetAt       time.Time
	StateAt     time.Time // the registry's last verdict, or the last use that worked
	AskedAt     time.Time // the last question to the registry, whatever came of it
	UsableSince time.Time // the sign-in, or when a refused one was accepted again
}

// String keeps the password out of what %v and %s make of a sign-in, which the
// text log writes too. %#v and JSON show it.
func (l Login) String() string { return "the sign-in to " + l.Registry }

// Host is the host's sign-ins during one call of an action.
type Host struct {
	env      core.Env
	engine   Engine
	lstat    func(string) (fs.FileInfo, error)
	readFile func(string) ([]byte, error)

	wait time.Duration // between two questions about a refused sign-in

	mu     sync.Mutex
	given  map[string]string  // the tags of the sign-ins that a Compose run finds since the last Sync, by registry
	judged map[string]verdict // of each sign-in that a registry was sent and asked about in this call, by tag
	used   map[string]bool    // the tags of the sign-ins that a registry took in this call
}

// New returns the host's sign-ins. engine is nil for a caller that asks no
// registry.
func New(env core.Env, engine Engine, lstat func(string) (fs.FileInfo, error), readFile func(string) ([]byte, error)) *Host {
	return &Host{env: env, engine: engine, lstat: lstat, readFile: readFile, wait: askAgain, judged: map[string]verdict{}, used: map[string]bool{}}
}

func passwordAD(registry string) string { return "docker_registry_logins.password_ct." + registry }

// querier is the database, or a transaction of it.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const columns = "registry, username, password_ct, tag, state, set_at, state_at, asked_at, usable_since"

// load returns every sign-in by registry. One whose password does not open is
// Unreadable and has none.
func (h *Host) load(ctx context.Context, q querier) ([]Login, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+columns+" FROM docker_registry_logins ORDER BY registry")
	if err != nil {
		return nil, fmt.Errorf("registryauth: read the sign-ins: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Login
	for rows.Next() {
		var (
			l      Login
			sealed []byte
			at     [4]string
		)
		if err := rows.Scan(&l.Registry, &l.Username, &sealed, &l.Tag, &l.State, &at[0], &at[1], &at[2], &at[3]); err != nil {
			return nil, fmt.Errorf("registryauth: read the sign-ins: %w", err)
		}
		for i, t := range []*time.Time{&l.SetAt, &l.StateAt, &l.AskedAt, &l.UsableSince} {
			if *t, err = time.Parse(timeFormat, at[i]); err != nil {
				return nil, fmt.Errorf("registryauth: read the sign-in to %s: %w", l.Registry, err)
			}
		}
		password, err := h.env.Sealer.Open(passwordAD(l.Registry), sealed)
		if err != nil {
			l.State = Unreadable
		}
		l.Password = string(password)
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("registryauth: read the sign-ins: %w", err)
	}
	return out, nil
}

// List returns every sign-in by registry, without its password.
func (h *Host) List(ctx context.Context) ([]Login, error) {
	logins, err := h.load(ctx, h.env.DB.Read())
	for i := range logins {
		logins[i].Password = ""
	}
	return logins, err
}

// Get returns the sign-in to registry, nil when there is none. An Unreadable
// one says whose it was and no more, so it cannot be put back once another has
// taken its place.
func (h *Host) Get(ctx context.Context, registry string) (*Login, error) {
	logins, err := h.load(ctx, h.env.DB.Read())
	if i := slices.IndexFunc(logins, func(l Login) bool { return l.Registry == registry }); i >= 0 {
		return &logins[i], err
	}
	return nil, err
}

// ErrFull refuses the sign-in to one more registry than a host keeps.
var ErrFull = func() error {
	msg := fmt.Sprintf("this host holds %d sign-ins, the most it keeps; remove one first", Max)
	return core.Definite(&errcode.Error{Code: errcode.InvalidInput, Detail: msg, Fields: []errcode.FieldError{{Path: "/registry", Message: msg}}})
}()

// Put stores l in place of the sign-in to its registry, if there is one. The
// caller calls Sync afterwards: an agent that stops in between leaves no entry
// in the file that no list shows. When either fails, it calls TakeBack.
func (h *Host) Put(ctx context.Context, l Login) error {
	if l.State == Unreadable {
		return core.Definite(fmt.Errorf("registryauth: %s has no password that could be stored", l))
	}
	sealed, err := h.env.Sealer.Seal(passwordAD(l.Registry), []byte(l.Password))
	if err != nil {
		return fmt.Errorf("registryauth: seal %s: %w", l, err)
	}
	err = h.env.DB.Write(ctx, func(tx *sql.Tx) error {
		var others int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM docker_registry_logins WHERE registry <> ?", l.Registry).Scan(&others); err != nil {
			return err
		}
		if others >= Max {
			return ErrFull
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO docker_registry_logins ("+columns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			l.Registry, l.Username, sealed, l.Tag, l.State, stamp(l.SetAt), stamp(l.StateAt), stamp(l.AskedAt), stamp(l.UsableSince)); err != nil {
			return err
		}
		return h.markDue(ctx, tx, l.Registry)
	})
	if err != nil {
		return fmt.Errorf("registryauth: store %s: %w", l, err)
	}
	return nil
}

func stamp(t time.Time) string { return t.UTC().Format(timeFormat) }

// Versions is, by registry, which sign-in is stored and since when it can be
// used. A registry whose version changed may answer otherwise than before.
func Versions(ctx context.Context, q querier) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT registry, tag || ' ' || usable_since FROM docker_registry_logins")
	if err != nil {
		return nil, fmt.Errorf("registryauth: read the versions of the sign-ins: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var registry, version string
		if err := rows.Scan(&registry, &version); err != nil {
			return nil, fmt.Errorf("registryauth: read the versions of the sign-ins: %w", err)
		}
		out[registry] = version
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("registryauth: read the versions of the sign-ins: %w", err)
	}
	return out, nil
}

// markDue has the next image check ask registry about each of its images, and
// the controller start that check at its next look at the host.
func (h *Host) markDue(ctx context.Context, tx *sql.Tx, registry string) error {
	rows, err := tx.QueryContext(ctx, "SELECT ref FROM docker_image_checks WHERE status NOT IN ('pinned', 'local')")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return err
		}
		if Of(ref) == registry {
			refs = append(refs, ref)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, ref := range refs {
		if _, err := tx.ExecContext(ctx, "UPDATE docker_image_checks SET retry_after = ? WHERE ref = ?", stamp(h.env.Clock.Now()), ref); err != nil {
			return err
		}
	}
	return nil
}
