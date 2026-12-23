package registryauth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/imagecheck"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// askTimeout is how long a registry has for an answer about a sign-in, and
	// askTogether how long several have that are asked at once.
	askTimeout  = 10 * time.Second
	askTogether = 15 * time.Second
	// askAgain is how long a refused sign-in waits before its registry is asked
	// about it again: Docker Hub locks an account out after ten wrong sign-ins
	// within five minutes.
	askAgain = 15 * time.Minute
)

// Ask has use request the image ref from its registry with the host's sign-in,
// or with the zero value where there is none that the registry takes. After a
// refusal the registry is asked about the sign-in itself. One that it no longer
// takes is set aside, one set aside that it takes again is used, and in both
// cases use is called once more, from the start.
//
// The error has a code and a text for the reader, and in its chain the reason
// that an image check gives. It holds nothing of what use answered, which may
// repeat the password. Only an Engine that cannot be reached and the end of ctx
// are returned as they are.
func (h *Host) Ask(ctx context.Context, ref string, use func(dockerapi.RegistryAuth) error) error {
	registry := Of(ref)
	for repeated := false; ; repeated = true {
		l, err := h.Get(ctx, registry)
		if err != nil {
			return err
		}
		auth := sent(l)
		if err = use(auth); err == nil {
			if auth != (dockerapi.RegistryAuth{}) {
				h.noteUse(ctx, *l)
			}
			return nil
		}
		answer, _ := dockerapi.ClassifyRegistry(err)
		switch {
		case ctx.Err() != nil:
			return fmt.Errorf("registryauth: request %s: %w", ref, ctx.Err())
		case errors.Is(err, dockerapi.ErrUnavailable):
			return err
		case answer == dockerapi.AnswerRefused, answer == dockerapi.AnswerLockedOut && auth != (dockerapi.RegistryAuth{}):
		default:
			return h.failed(ref, auth, err)
		}
		now, getErr := h.Get(ctx, registry)
		if getErr != nil {
			return getErr
		}
		v := h.judge(ctx, request{tagSent(l), now})
		switch {
		case ctx.Err() != nil:
			return fmt.Errorf("registryauth: request %s: %w", ref, ctx.Err())
		case v.again && !repeated:
		case v.open != nil:
			return v.open
		case answer == dockerapi.AnswerLockedOut && v.reason() == imagecheck.ReasonNoAccess:
			// It takes the sign-in, so what it said of the request is the reason.
			return h.unanswered(registry, auth, err)
		default:
			return errcode.Wrap(errcode.DockerRegistryRefused, v.reason(), h.words(ctx, Name(registry)+" refused "+ref, registry, v.refusal))
		}
	}
}

// sent is what a request is made with when l is stored.
func sent(l *Login) dockerapi.RegistryAuth {
	if tagSent(l) == "" {
		return dockerapi.RegistryAuth{}
	}
	return l.auth()
}

// tagSent is the tag of the sign-in that a request is made with when l is
// stored, "" for none.
func tagSent(l *Login) string {
	if l == nil || l.State != Accepted && l.State != Unchecked {
		return ""
	}
	return l.Tag
}

func (l Login) auth() dockerapi.RegistryAuth {
	return dockerapi.RegistryAuth{Username: l.Username, Password: l.Password, ServerAddress: Key(l.Registry)}
}

// failed is what a person reads when Docker did not get ref for err, which is no
// refusal.
func (h *Host) failed(ref string, auth dockerapi.RegistryAuth, err error) *errcode.Error {
	registry := Of(ref)
	code, detail := errcode.DockerPullFailed, ""
	switch answer, _ := dockerapi.ClassifyRegistry(err); answer {
	case dockerapi.AnswerNotFound:
		code, detail = errcode.NotFound, Name(registry)+" has no image "+ref
	case dockerapi.AnswerNoPlatform:
		detail = Name(registry) + " has " + ref + ", but not for this host's platform"
	case dockerapi.AnswerNoSpace:
		detail = "the disk of this host is full, so Docker could not store " + ref
	case dockerapi.AnswerOther:
		h.logAnswer(registry, auth, err)
		detail = "Docker could not pull " + ref + "; the agent's log has its answer"
	default:
		return h.unanswered(registry, auth, err)
	}
	return errcode.Wrap(code, imagecheck.Reason(imagecheck.ReasonOf(err)), detail)
}

// unanswered is Unanswered with the reason of an image check.
func (h *Host) unanswered(registry string, auth dockerapi.RegistryAuth, err error) *errcode.Error {
	e := h.Unanswered(registry, auth, err)
	e.Err = imagecheck.Reason(imagecheck.ReasonOf(err))
	if answer, _ := dockerapi.ClassifyRegistry(err); answer == dockerapi.AnswerLockedOut {
		e.Err = errors.Join(e.Err, imagecheck.ErrLockedOut)
	}
	return e
}

// noteUse moves the time at which l's registry last took it, once in a call of
// an action.
func (h *Host) noteUse(ctx context.Context, l Login) {
	h.mu.Lock()
	noted := h.used[l.Tag]
	h.used[l.Tag] = true
	h.mu.Unlock()
	if noted {
		return
	}
	if err := h.env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE docker_registry_logins SET state_at = ? WHERE registry = ? AND tag = ? AND state = ?",
			stamp(h.env.Clock.Now()), l.Registry, l.Tag, l.State)
		return err
	}); err != nil {
		h.env.Log.Warn("docker: the use of a registry sign-in could not be noted", "registry", l.Registry, "error", err)
	}
}

// Recheck asks about each refused sign-in whose wait is over, all at once, ahead
// of an image check. In a check that nobody forced one waits for almost a day,
// as an image does, in the rest of this call too.
func (h *Host) Recheck(ctx context.Context, force bool) error {
	if !force {
		h.wait = imagecheck.Interval
	}
	logins, err := h.load(ctx, h.env.DB.Read())
	if err != nil {
		return err
	}
	var refused []request
	for i := range logins {
		if logins[i].State == Refused {
			refused = append(refused, request{now: &logins[i]})
		}
	}
	h.judgeAll(ctx, refused)
	return nil
}

// refusal is why a registry does not give an image, as far as the host's
// sign-in tells: it answers the same for an image that does not exist.
type refusal int

const (
	noneStored        refusal = iota // no sign-in was sent, and there is none
	unreadable                       // nor could the one that is stored be sent
	setAside                         // the registry does not take the stored one
	takenBack                        // it was asked without the stored one, which it takes again
	changed                          // it was asked with another one than is stored now, or without one
	noAccess                         // it takes the stored one
	noAccessUnchecked                // it may take any
)

func (r refusal) reason() imagecheck.Reason {
	switch r {
	case noneStored, unreadable:
		return imagecheck.ReasonSignIn
	case setAside, takenBack, changed:
		return imagecheck.ReasonSignInRefused
	}
	return imagecheck.ReasonNoAccess
}

// enableModule is the next step while nobody can list or change the sign-ins.
const enableModule = "turn the docker module on to change its sign-ins"

// words are what a person reads of r. who says which registry refused what.
func (h *Host) words(ctx context.Context, who, registry string, r refusal) string {
	const tab = " under Registries on the host's Docker tab"
	var why, step string
	switch r {
	case noneStored:
		why, step = "it asks for a sign-in, or has no such image", "an admin can sign in"+tab
	case unreadable:
		why, step = "the sign-in stored on this host cannot be read", "an admin can sign in again"+tab
	case setAside:
		why, step = "it no longer accepts the sign-in stored on this host", "an admin can replace it"+tab+", and Check now there asks "+Name(registry)+" again"
	case takenBack:
		return who + ": it was asked without the sign-in stored on this host, which it accepts again; try again"
	case changed:
		return who + ": the sign-in stored on this host changed while it was asked; try again"
	case noAccess:
		why, step = "the stored sign-in may not read it, or there is no such image; a token may lack the permission", "an admin can replace the sign-in"+tab
	case noAccessUnchecked:
		why, step = "the stored sign-in may not read it or its password is wrong, or there is no such image; a token may lack the permission",
			"an admin can replace the sign-in"+tab
	}
	if h.moduleOff(ctx) {
		step = enableModule
	}
	// Docker looks a sign-in up by the name that the image has.
	if stored, _ := Normalize(registry); r == noneStored && stored != "" && stored != registry {
		step = "no sign-in reaches it under this name: write " + stored + " in place of " + registry
	}
	return who + ": " + why + "; " + step
}

// moduleOff reports whether nobody can list or change the sign-ins, though the
// other modules go on using them.
func (h *Host) moduleOff(ctx context.Context) bool {
	var on string
	err := h.env.DB.Read().QueryRowContext(ctx, "SELECT value FROM core_meta WHERE key = ?", "module_enabled."+owner).Scan(&on)
	return err == nil && on == "0"
}

// verdict is what the refusal of a request comes down to.
type verdict struct {
	refusal
	again bool           // the next request is made with something else
	open  *errcode.Error // set when the registry did not say whether it takes the sign-in it was sent
}

// request is one that a registry refused: the tag of the sign-in that it was
// made with, "" for none, and what is stored for the registry now.
type request struct {
	sent string
	now  *Login
}

// judge says what the refusal of r comes down to. It asks the registry about the
// stored sign-in: about one that it was sent once in a call of an action, and
// about one set aside when its wait is over. A refusal says nothing about another
// one than r was made with: it was replaced, set aside or taken back meanwhile.
func (h *Host) judge(ctx context.Context, r request) verdict {
	l := r.now
	switch {
	case r.sent != tagSent(l):
		return verdict{refusal: changed, again: true}
	case l == nil:
		return verdict{refusal: noneStored}
	case l.State == Unreadable:
		return verdict{refusal: unreadable}
	case l.State == Refused:
		if err := h.askAbout(ctx, *l, h.wait); err != nil {
			_ = h.open(l, err) // which logs an odd answer
			return verdict{refusal: setAside}
		}
		h.remember(l, verdict{refusal: noAccess})
		return verdict{refusal: takenBack, again: true}
	}
	h.mu.Lock()
	v, asked := h.judged[l.Tag]
	h.mu.Unlock()
	if asked {
		return v
	}
	switch err := h.askAbout(ctx, *l, h.wait); {
	case errors.Is(err, errRefused):
		v = verdict{refusal: setAside, again: true}
	case l.State == Unchecked:
		_ = h.open(l, err) // which logs an odd answer
		v = verdict{refusal: noAccessUnchecked}
	default:
		v = verdict{refusal: noAccess, open: h.open(l, err)}
	}
	h.remember(l, v)
	return v
}

func (h *Host) remember(l *Login, v verdict) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.judged[l.Tag] = v
}

// open is what a person reads when err, of a question about l, is no verdict,
// and nil when it is one.
func (h *Host) open(l *Login, err error) *errcode.Error {
	if err == nil || errors.Is(err, errRefused) {
		return nil
	}
	return h.unanswered(l.Registry, l.auth(), err)
}

// judgeAll is judge of several requests at once.
func (h *Host) judgeAll(ctx context.Context, refused []request) []verdict {
	ctx, cancel := context.WithTimeout(ctx, askTogether)
	defer cancel()
	out := make([]verdict, len(refused))
	var wg sync.WaitGroup
	for i, r := range refused {
		wg.Go(func() { out[i] = h.judge(ctx, r) })
	}
	wg.Wait()
	return out
}

// What askAbout answers of a sign-in that its registry does not take, and of
// one that nobody can send.
var (
	errRefused    = errors.New("registryauth: the registry refuses the sign-in")
	errUnreadable = errors.New("registryauth: the stored password of the sign-in cannot be read")
)

// askAbout has the Engine ask l's registry whether it takes l, stores the
// answer and brings the file in line with it. nil means that it does, and
// errRefused that it does not, also because it has locked the account out.
// errUnreadable means that l was not asked about. Any other error says nothing
// about l and leaves its state; one of the Engine's may repeat the password.
//
// A refused l stays refused until wait has passed since the last question of any
// process about it. The question is claimed first, so one without an answer
// counts too. An unchecked l stays so when its registry takes it, which may
// take anything; a refusal shows that it does look at passwords.
func (h *Host) askAbout(ctx context.Context, l Login, wait time.Duration) error {
	now := h.env.Clock.Now()
	switch {
	case l.State == Unreadable:
		return errUnreadable
	case l.State == Refused && now.Before(l.AskedAt.Add(wait)):
		return errRefused
	}
	claimed := false
	if err := h.env.DB.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE docker_registry_logins SET asked_at = ? WHERE registry = ? AND tag = ? AND (state <> 'refused' OR asked_at = ?)",
			stamp(now), l.Registry, l.Tag, stamp(l.AskedAt))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		claimed = n > 0
		return err
	}); err != nil {
		return fmt.Errorf("registryauth: claim a question about %s: %w", l, err)
	}
	if !claimed {
		// Another process has just asked, or l is no longer what is stored.
		return errRefused
	}

	state := Accepted
	limited, cancel := context.WithTimeout(ctx, askTimeout)
	err := h.engine.CheckAuth(limited, l.auth())
	cancel()
	switch answer, _ := dockerapi.ClassifyRegistry(err); {
	case err == nil && l.State == Unchecked:
		return nil
	case err == nil:
	case answer == dockerapi.AnswerRefused, answer == dockerapi.AnswerLockedOut:
		state = Refused
	default:
		return err
	}
	changed, err := h.setState(ctx, l, state)
	if err != nil {
		return err
	}
	if changed {
		h.env.Log.Info("docker: a registry sign-in changed its state", "registry", l.Registry, "state", state)
		h.trySync(ctx)
	}
	if state == Refused {
		return errRefused
	}
	return nil
}

// setState stores what l's registry says of l now and reports whether that is
// something new. An answer about a password that was replaced meanwhile counts
// for nothing.
func (h *Host) setState(ctx context.Context, l Login, state string) (changed bool, err error) {
	now := h.env.Clock.Now()
	err = h.env.DB.Write(ctx, func(tx *sql.Tx) error {
		var was string
		err := tx.QueryRowContext(ctx, "SELECT state FROM docker_registry_logins WHERE registry = ? AND tag = ?", l.Registry, l.Tag).Scan(&was)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE docker_registry_logins SET state = ?, state_at = ? WHERE registry = ?", state, stamp(now), l.Registry); err != nil {
			return err
		}
		if changed = was != state; !changed || state != Accepted {
			return nil
		}
		if _, err := tx.ExecContext(ctx, "UPDATE docker_registry_logins SET usable_since = ? WHERE registry = ?", stamp(now), l.Registry); err != nil {
			return err
		}
		return h.markDue(ctx, tx, l.Registry)
	})
	if err != nil {
		return false, fmt.Errorf("registryauth: store the state of %s: %w", l, err)
	}
	return changed, nil
}
