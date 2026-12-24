package headscale

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// keyAD is what the API key is sealed with.
	keyAD = "headscale_server.api_key_ct.1"
	// keyLife is how long an API key works, keyLifeFlag the same for the server's command, and keySpare how much of it is
	// left when it is due for another one.
	keyLife     = 90 * 24 * time.Hour
	keyLifeFlag = "90d"
	keySpare    = 30 * 24 * time.Hour
)

var apiKeyForm = lazyregexp.New(`^hskey-api-([A-Za-z0-9_-]{12})-[A-Za-z0-9_-]{64}$`)

// apiKeyOf reads what the command that makes an API key prints, one JSON string, and returns the key and its prefix.
func apiKeyOf(out []byte) (key, prefix string, ok bool) {
	if json.Unmarshal(out, &key) != nil {
		return "", "", false
	}
	form := apiKeyForm.FindStringSubmatch(key)
	if form == nil {
		return "", "", false
	}
	return key, form[1], true
}

// short holds what a command prints that has little to say.
type short struct{ bytes.Buffer }

func (s *short) Write(p []byte) (int, error) {
	if s.Len()+len(p) > 4<<10 {
		return 0, errors.New("headscale: the command prints more than it should")
	}
	return s.Buffer.Write(p)
}

// makeKey has the server make an API key and records it, sealed, in r. The command needs no older key, so a server whose
// key is lost gets one as well. What it prints reaches no error and no log, since it holds the key.
func (m module) makeKey(ctx context.Context, env core.Env, r *row) error {
	var out short
	code, _, err := m.d.docker.ExecAttach(ctx, containerName,
		dockerapi.ExecCreate{Cmd: []string{"headscale", "apikeys", "create", "--expiration", keyLifeFlag, "--output", "json"}}, nil, &out)
	if err != nil {
		return dockerError("run the command that makes an API key", err)
	}
	if code != 0 {
		return refuse(errcode.HeadscaleNotReady, "the server's command that makes an API key ended with exit status %d", code)
	}
	key, prefix, ok := apiKeyOf(bytes.TrimSpace(out.Bytes()))
	if !ok {
		return refuse(errcode.HeadscaleNotReady, "the server's command that makes an API key printed something else")
	}
	sealed, err := env.Sealer.Seal(keyAD, []byte(key))
	if err != nil {
		return err
	}
	now := env.Clock.Now()
	r.APIKeyCT, r.APIKeyPrefix, r.APIKeyExpires = sealed, prefix, now.Add(keyLife)
	return saveKey(ctx, env.DB, now, r)
}

// everyOther stands in the record for each API key of the server but the one that Darkpanel holds: whoever took one from
// a lost host or an old backup would otherwise keep the power over the network.
const everyOther = "*"

// dropKeys deletes the API keys of the server that r says have to go. Past one that stays it goes on, and fails then; r
// goes on saying so until none is left.
func (m module) dropKeys(ctx context.Context, env core.Env, r *row) error {
	if r.OldKeyPrefix == "" {
		return nil
	}
	api, err := m.client(env, r)
	if err != nil {
		return err
	}
	keys, err := api.APIKeys(ctx)
	errs := []error{err}
	for _, k := range keys {
		if k.Prefix == r.OldKeyPrefix || r.OldKeyPrefix == everyOther && k.Prefix != r.APIKeyPrefix {
			errs = append(errs, api.DeleteAPIKey(ctx, k.Prefix))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return m.answer(ctx, env, r, err)
	}
	r.OldKeyPrefix = ""
	return saveKey(ctx, env.DB, env.Clock.Now(), r)
}

func (m module) keyRenew() core.ActionDef {
	return core.DefineMutating[wire.APIKeyInput, wire.APIKey](changing("apikey.renew",
		"Make another API key for Darkpanel at the Headscale server of this host when the present one ends soon or is refused.", core.ClassCompensable,
		core.ActionSpec{LockKeys: []string{ID + ".apikey"}, ApplyTimeout: 45 * time.Second, ForwardOnly: true, Converges: true}), keyRenewal{m: m})
}

type keyRenewal struct{ m module }

// keyCare is what a renewal has to do.
type keyCare struct {
	r       *row
	refused bool // the server does not accept the key
	due     bool // another key is made
}

// prepare asks the server about the key. One that cannot be opened is as good as a refused one.
func (h keyRenewal) prepare(ctx context.Context, env core.Env, in wire.APIKeyInput) (keyCare, error) {
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return keyCare{}, err
	}
	if r.Phase != wire.PhaseReady {
		return keyCare{}, refuse(errcode.HeadscaleNotReady, "%s", h.m.trouble(ctx, env, r))
	}
	c := keyCare{r: r}
	if api, cerr := h.m.client(env, r); cerr != nil {
		c.refused, err = true, healthy(ctx, hsapi.New(h.m.d.base(r.Address), "", h.m.toServer(r)))
	} else if err = api.Check(ctx); errors.Is(err, hsapi.ErrKeyRefused) {
		c.refused, err = true, nil
	}
	if err != nil {
		return keyCare{}, h.m.answer(ctx, env, r, err)
	}
	c.due = c.refused || in.Force || r.APIKeyExpires.Sub(env.Clock.Now()) < keySpare
	return c, nil
}

func (h keyRenewal) Plan(ctx context.Context, env core.Env, in wire.APIKeyInput) (core.PlanOutcome, error) {
	c, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	const left = ", which could not be deleted the last time"
	var diff []core.DiffLine
	if c.due {
		diff = append(diff, line("+", "API key that works for 90 days, sealed on this host"))
	}
	switch old := c.r.OldKeyPrefix; {
	case c.refused:
		diff = append(diff, line("-", "every other API key of the server, since it refuses the present one: its data may be an older copy"))
	case old == everyOther:
		diff = append(diff, line("-", "every other API key of the server%s", left))
	case old != "":
		diff = append(diff, line("-", "the API key before the present one%s", left))
	}
	if c.due && !c.refused {
		diff = append(diff, line("-", "the API key that Darkpanel held before"))
	}
	return core.PlanOutcome{Diff: diff, StateHash: stateHash(c.r.ChangeID, c.r.APIKeyPrefix, c.r.OldKeyPrefix, c.refused, c.due)}, nil
}

func (h keyRenewal) Apply(ctx context.Context, env core.Env, in wire.APIKeyInput) (wire.APIKey, error) {
	c, err := h.prepare(ctx, env, in)
	if err != nil {
		return wire.APIKey{}, err
	}
	r := c.r
	// Another key first would leave nobody who knows of these.
	if !c.refused {
		if err := h.m.dropKeys(ctx, env, r); err != nil && c.due {
			return wire.APIKey{}, keysLeft("no other API key was made, since one that has to go is still there: ", err)
		} else if err != nil {
			return wire.APIKey{}, keysLeft(wire.OlderKeyLeft, err)
		}
	}
	if c.due {
		if r.OldKeyPrefix = r.APIKeyPrefix; c.refused {
			r.OldKeyPrefix = everyOther
		}
		if err := h.m.makeKey(ctx, env, r); err != nil {
			return wire.APIKey{}, err
		}
	}
	out := wire.APIKey{Renewed: c.due, Expires: r.APIKeyExpires}
	if err := h.Verify(ctx, env, in, out); err != nil {
		return wire.APIKey{}, err
	}
	if c.due && !r.RelaysFrom.IsZero() {
		if err := h.m.refreshRelays(ctx, env); err != nil {
			env.Log.Warn("headscale: the relay list stays as it is", "error", err)
		}
	}
	if err := h.m.dropKeys(ctx, env, r); err != nil {
		return wire.APIKey{}, keysLeft(wire.OlderKeyLeft, err)
	}
	return out, nil
}

// keysLeft is why a renewal failed that could not delete each key that has to go. The next one begins with that.
func keysLeft(begin string, err error) error {
	return errcode.Wrap(errcode.From(err).Code, err, begin+said(err))
}

// refreshRelays gives the running server Tailscale's present relay list, which it reads again by itself. A change that
// writes the configuration too holds the container meanwhile: then that change or the next renewal does it.
func (m module) refreshRelays(ctx context.Context, env core.Env) error {
	text, from, err := m.relays(ctx, env, nil)
	if err != nil {
		return err
	}
	// The key goes with the change's own at its end.
	held, err := lifecycle.HoldLockKey(ctx, env.DB, lockKey, env.ChangeID)
	if err != nil || !held {
		return err
	}
	r, err := m.deployed(ctx, env)
	if err != nil || r.Phase != wire.PhaseReady || r.RelaysFrom.IsZero() {
		return err
	}
	if err := m.put(ctx, env, []file{{name: relaysFile, text: text, mode: configMode}}); err != nil {
		return err
	}
	r.RelaysFrom = from
	return saveServer(ctx, env.DB, env.Clock.Now(), r)
}

func (h keyRenewal) Verify(ctx context.Context, env core.Env, _ wire.APIKeyInput, _ wire.APIKey) error {
	r, api, err := h.m.open(ctx, env)
	if err != nil {
		return err
	}
	return h.m.answer(ctx, env, r, api.Check(ctx))
}
