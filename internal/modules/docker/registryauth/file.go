package registryauth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
)

const (
	// owner is the module that declares the directory of the file.
	owner    = "docker"
	fileName = "config.json"
	file     = engine.DockerConfigDir + "/" + fileName
)

// LockPrefix starts the lock key of the changes of a registry's sign-in, and
// the resource of their effect. It is not the lock of the docker module, which a
// pull holds for half an hour: a sign-in changes no container.
const LockPrefix = owner + ".registry:"

// noEntry is the file without a sign-in. When a file names no registry at all, the
// Docker CLI looks for a credential helper on the host and runs it as root, and one
// that fails without somebody's desktop session stops the pull of a public image
// too. So it names one that cannot exist.
const (
	noRegistry = "none.invalid"
	noEntry    = `{"auths":{"` + noRegistry + `":{}}}` + "\n"
)

// takeBackTimeout bounds a TakeBack.
const takeBackTimeout = 10 * time.Second

// errForeign refuses somebody else's directory in the place of the file's.
var errForeign = core.Definite(errcode.New(errcode.DockerComposeUnavailable, engine.DockerConfigDir+" exists and is not Darkpanel's; move it away"))

// render is the file for logins, which has an entry for each that a registry
// may be sent. An unreadable one is left out like a refused one, so that it
// stops no Compose run.
func (h *Host) render(logins []Login) []byte {
	type entry struct {
		Auth string `json:"auth"`
	}
	auths := map[string]entry{}
	for _, l := range logins {
		switch l.State {
		case Accepted, Unchecked:
			auths[Key(l.Registry)] = entry{base64.StdEncoding.EncodeToString([]byte(l.Username + ":" + l.Password))}
		case Unreadable:
			h.env.Log.Warn("docker: a stored registry sign-in cannot be read, so Compose runs without it", "registry", l.Registry)
		}
	}
	if len(auths) == 0 {
		return []byte(noEntry)
	}
	b, _ := json.Marshal(map[string]any{"auths": auths})
	return append(b, '\n')
}

// Sync brings the file in line with the rows, after a sign-in changed and
// before every Compose run that may pull. Without a row it leaves what root wrote
// there alone, so entries made by hand go on working until the first sign-in, and
// fills a missing or empty file with noEntry. Few hosts need that, so nothing stops
// a run that fails to write it.
//
// The rows are read and the file is written inside one write transaction, whose
// lock holds between the agent and its tasks too: no process brings an entry
// back that another has just removed.
func (h *Host) Sync(ctx context.Context) error {
	data, signedIn, err := h.outdated(ctx, h.env.DB.Read())
	if err != nil || data == nil {
		return err
	}
	if err = h.bring(ctx); err != nil && !signedIn {
		h.env.Log.Warn("docker: the Docker configuration of a host without a registry sign-in could not be written", "error", err)
		return nil
	}
	return err
}

// bring writes the file, and makes its directory first when it is missing.
func (h *Host) bring(ctx context.Context) error {
	exists, err := h.directory(ctx)
	if err != nil {
		return err
	}
	if !exists {
		// Its first use records it in a transaction of its own.
		maker, ok := h.env.Files.(core.DirMaker)
		if !ok {
			return errors.New("registryauth: the file provider cannot create directories")
		}
		if err := maker.MakeDir(ctx, owner, engine.DockerConfigDir); err != nil {
			return unavailable(err, "%s cannot be made", engine.DockerConfigDir)
		}
	}
	return h.env.DB.Write(ctx, func(tx *sql.Tx) error {
		data, _, err := h.outdated(ctx, tx)
		if err != nil || data == nil {
			return err
		}
		if err := h.write(ctx, data); err != nil {
			return unavailable(err, "%s cannot be written", file)
		}
		return nil
	})
}

// trySync is Sync for a caller that has done its work without it: the next
// Compose run writes the file before it starts.
func (h *Host) trySync(ctx context.Context) {
	if err := h.Sync(ctx); err != nil {
		h.env.Log.Warn("docker: the registry sign-ins could not be written for Compose", "error", err)
	}
}

// outdated returns what the file has to hold for the rows, nil when it does, and
// whether there is any row. Without one, what root wrote is right as it is. It
// notes which sign-ins a run finds.
func (h *Host) outdated(ctx context.Context, q querier) (want []byte, signedIn bool, err error) {
	logins, err := h.load(ctx, q)
	if err != nil {
		return nil, false, err
	}
	given := map[string]string{}
	for _, l := range logins {
		given[l.Registry] = tagSent(&l)
	}
	h.mu.Lock()
	h.given = given
	h.mu.Unlock()

	signedIn = len(logins) > 0
	have, err := h.readFile(file)
	missing := errors.Is(err, fs.ErrNotExist)
	switch {
	case !signedIn && !missing && (err != nil || byHand(have)):
		return nil, false, nil
	case err != nil && !missing:
		return nil, signedIn, unavailable(err, "%s cannot be read", file)
	}
	if want = h.render(logins); bytes.Equal(want, have) {
		want = nil
	}
	return want, signedIn, nil
}

func (h *Host) write(ctx context.Context, data []byte) error {
	return h.env.Files.WriteManaged(ctx, owner, engine.DockerConfigDir, fileName, data, 0o600, 0, 0)
}

func unavailable(cause error, format string, args ...any) error {
	return core.Definite(errcode.Wrap(errcode.DockerComposeUnavailable, cause, fmt.Sprintf(format, args...)))
}

// InSync returns nil when the file holds what the rows say, and else that it
// does not.
func (h *Host) InSync(ctx context.Context) error {
	data, signedIn, err := h.outdated(ctx, h.env.DB.Read())
	if err == nil && data != nil && signedIn {
		err = fmt.Errorf("registryauth: %s does not hold the stored sign-ins", file)
	}
	return err
}

// CheckDir refuses somebody else's directory in the place of the file's. A
// missing one is made when it is needed.
func (h *Host) CheckDir(ctx context.Context) error {
	_, err := h.directory(ctx)
	return err
}

func (h *Host) directory(ctx context.Context) (exists bool, err error) {
	_, err = h.lstat(engine.DockerConfigDir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("registryauth: look for %s: %w", engine.DockerConfigDir, err)
	}
	owned, err := h.env.Files.Owns(ctx, owner, engine.DockerConfigDir)
	if err == nil && !owned {
		err = errForeign
	}
	return true, err
}

// ByHand returns what root wrote into the file: the registries that it has an
// entry for and no row names, and the names of its other settings, each sorted.
// The first sign-in replaces them all.
func (h *Host) ByHand(ctx context.Context) (registries, settings []string, err error) {
	data, err := h.readFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, unavailable(err, "%s cannot be read", file)
	}
	logins, err := h.load(ctx, h.env.DB.Read())
	if err != nil {
		return nil, nil, err
	}
	registries, settings, _ = entries(data)
	return slices.DeleteFunc(registries, func(r string) bool { return has(logins, r) }), settings, nil
}

func has(logins []Login, registry string) bool {
	return slices.ContainsFunc(logins, func(l Login) bool { return l.Registry == registry })
}

// entries are the registries that a file of Docker's has an entry for, without
// noEntry's, and the names of its other settings, each sorted. valid is false for
// what is no such file, of which Docker reads nothing.
func entries(data []byte) (registries, settings []string, valid bool) {
	var (
		config struct {
			Auths map[string]json.RawMessage `json:"auths"`
		}
		all map[string]json.RawMessage
	)
	if json.Unmarshal(data, &config) != nil || json.Unmarshal(data, &all) != nil {
		return nil, nil, false
	}
	for key := range config.Auths {
		if key != noRegistry {
			registries = append(registries, entryRegistry(key))
		}
	}
	for name := range all {
		// Docker reads the names regardless of case, as Unmarshal does.
		if !strings.EqualFold(name, "auths") {
			settings = append(settings, name)
		}
	}
	slices.Sort(registries)
	slices.Sort(settings)
	return slices.Compact(registries), settings, true
}

// byHand reports whether a file holds more than noEntry, or is none of Docker's.
func byHand(data []byte) bool {
	registries, settings, valid := entries(data)
	return !valid || len(registries)+len(settings) > 0
}

// entryRegistry is the registry of an entry's key, which may be an address:
// Docker goes by its host.
func entryRegistry(key string) string {
	host := strings.TrimPrefix(strings.TrimPrefix(key, "https://"), "http://")
	host, _, _ = strings.Cut(host, "/")
	host = host[strings.LastIndex(host, "@")+1:]
	if registry, problem := Normalize(host); problem == "" {
		return registry
	}
	return host
}

// Remove deletes the sign-in to registry, if there is one, from the file and
// from the rows. When the file can be neither written nor deleted, nothing has
// changed: no entry stays in it that no list shows. What a sign-in replaced is
// kept for its undo alone, which is over then.
func (h *Host) Remove(ctx context.Context, registry string) error {
	return h.remove(ctx, func(l Login) bool { return l.Registry == registry }, nil)
}

// RemoveAll is Remove of every sign-in. It leaves a file without one alone.
func (h *Host) RemoveAll(ctx context.Context) error {
	return h.remove(ctx, func(Login) bool { return true }, nil)
}

// TakeBack undoes Put(l) when it or the Sync after it failed, as if nobody had
// signed in. former is what Get found before: it is stored again, and without
// one, or with one that is Unreadable and of no use, l is removed. Unlike
// Remove it spares what root signed in to by hand, l's registry included. It
// goes on when ctx has ended, which may be why the Sync failed.
func (h *Host) TakeBack(ctx context.Context, l Login, former *Login) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), takeBackTimeout)
	defer cancel()
	stored := func(x Login) bool { return x.Registry == l.Registry && x.Tag == l.Tag }
	switch {
	case former == nil:
		return h.remove(ctx, stored, &l)
	case former.State == Unreadable:
		return h.remove(ctx, stored, nil)
	}
	if err := h.Put(ctx, *former); err != nil {
		return err
	}
	h.trySync(ctx)
	return nil
}

// remove is Remove of the sign-ins that gone picks. failed is the one of them
// that Sync could not write, nil for a sign-out.
func (h *Host) remove(ctx context.Context, gone func(Login) bool, failed *Login) error {
	return h.env.DB.Write(ctx, func(tx *sql.Tx) error {
		logins, err := h.load(ctx, tx)
		if err != nil {
			return err
		}
		var removed, rest []Login
		for _, l := range logins {
			if gone(l) {
				removed = append(removed, l)
			} else {
				rest = append(rest, l)
			}
		}
		if len(removed) == 0 {
			return nil
		}
		if err := h.shrink(ctx, removed, rest, failed); err != nil {
			return err
		}
		for _, l := range removed {
			if _, err := tx.ExecContext(ctx, "DELETE FROM docker_registry_logins WHERE registry = ?", l.Registry); err != nil {
				return fmt.Errorf("registryauth: remove %s: %w", l, err)
			}
			if err := errors.Join(lifecycle.CloseUndoWindow(ctx, tx, LockPrefix+l.Registry), h.markDue(ctx, tx, l.Registry)); err != nil {
				return fmt.Errorf("registryauth: remove %s: %w", l, err)
			}
		}
		return nil
	})
}

// shrink takes the entries of removed out of the file and leaves those of rest.
// It deletes the file when no sign-in is left for it or when it cannot be
// written: the next Sync brings the other entries back. A file without an entry
// of removed stays as it is: it may be what root made by hand, where the Sync of a
// sign-in was cut off.
func (h *Host) shrink(ctx context.Context, removed, rest []Login, failed *Login) error {
	// Nothing is asked of a missing directory: whoever makes it at this moment
	// holds its lock and waits for this transaction to record it.
	switch exists, err := h.directory(ctx); {
	case errors.Is(err, errForeign), err == nil && !exists:
		return nil
	case err != nil:
		return err
	}
	sweeper, ok := h.env.Files.(core.ManagedSweeper)
	if !ok {
		return errors.New("registryauth: the file provider cannot clear a managed directory")
	}
	if err := sweeper.SweepManaged(ctx, owner, engine.DockerConfigDir, fileName); err != nil {
		return unavailable(err, "%s cannot be cleared of an unfinished file", engine.DockerConfigDir)
	}
	have, err := h.readFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	// Without another sign-in the file is root's, unless Sync wrote it for the
	// one that failed.
	if failed != nil && len(rest) == 0 && !bytes.Equal(have, h.render([]Login{*failed})) {
		return nil
	}
	registries, _, valid := entries(have)
	if valid && !slices.ContainsFunc(registries, func(r string) bool { return has(removed, r) }) {
		return nil
	}
	if len(rest) > 0 {
		if err = h.write(ctx, h.render(rest)); err == nil {
			return nil
		}
		h.env.Log.Warn("docker: the file of the registry sign-ins cannot be written without one of them and is deleted", "error", err)
	}
	if err := h.env.Files.RemoveManaged(ctx, owner, engine.DockerConfigDir, fileName); err != nil {
		return unavailable(err, "%s can be neither written nor deleted", file)
	}
	return nil
}
