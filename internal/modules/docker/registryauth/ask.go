package registryauth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// askTimeout is how long a registry has for an answer about a sign-in.
	askTimeout = 10 * time.Second
	// askAgain is how long a refused sign-in waits before its registry is asked
	// about it again: Docker Hub locks an account out after ten wrong sign-ins
	// within five minutes.
	askAgain = 15 * time.Minute
)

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
// counts too. An unchecked l is never asked about: its registry may take
// anything, so a yes would say nothing.
func (h *Host) askAbout(ctx context.Context, l Login, wait time.Duration) error {
	now := h.env.Clock.Now()
	switch {
	case l.State == Unreadable:
		return errUnreadable
	case l.State == Unchecked:
		return nil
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
	err := h.engine.CheckAuth(limited, dockerapi.RegistryAuth{Username: l.Username, Password: l.Password, ServerAddress: Key(l.Registry)})
	cancel()
	if err != nil {
		switch answer, _ := dockerapi.ClassifyRegistry(err); answer {
		case dockerapi.AnswerRefused, dockerapi.AnswerLockedOut:
			state = Refused
		default:
			return err
		}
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
