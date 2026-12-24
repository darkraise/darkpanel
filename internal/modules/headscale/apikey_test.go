package headscale

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

// apiKeys are the prefixes of the keys to the server's interface.
func (r *rig) apiKeys() []string {
	r.t.Helper()
	keys, err := r.somebody().APIKeys(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys[:len(keys)-1] { // the last one is that of somebody
		out = append(out, k.Prefix)
	}
	return out
}

func (r *rig) row() *row {
	r.t.Helper()
	s, err := loadRow(r.t.Context(), r.db)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

// TestAPIKeyRenew: a key with more than 30 days left stays, any other gives way to a new one and is deleted. A renewal
// that does not get there fails, says so in the status, and is repeated by the next one before that makes a key. Where
// the server refuses the key, as on data from an older copy, no other key survives.
func TestAPIKeyRenew(t *testing.T) {
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	first := r.row().APIKeyPrefix
	renews := func(in wire.APIKeyInput, lines ...string) {
		t.Helper()
		p, err := r.plan("apikey.renew", in)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Split(strings.TrimSuffix(text(p), "\n"), "\n"); len(lines) != len(p.Diff) || len(lines) > 0 && !slices.Equal(got, lines) {
			t.Errorf("the plan is\n%s", text(p))
		}
		out := decoded[wire.APIKey](r, r.done("apikey.renew", in).Output)
		if due := slices.ContainsFunc(lines, func(l string) bool { return l[0] == '+' }); out.Renewed != due || !out.Expires.Equal(r.row().APIKeyExpires) {
			t.Errorf("the renewal answers %+v, want a new key: %v", out, due)
		}
	}
	const made, gone = "+ API key that works for 90 days, sealed on this host", "- the API key that Darkpanel held before"
	r.clock.Advance(keyLife - keySpare - time.Hour)
	renews(wire.APIKeyInput{})
	if got := r.apiKeys(); !slices.Equal(got[:1], []string{first}) {
		t.Errorf("a key with more than 30 days left was replaced: %q", got)
	}
	if s := r.status(); s.Key != wire.KeyOK {
		t.Errorf("with more than 30 days left the key is %s", s.Key)
	}
	r.clock.Advance(2 * time.Hour)
	if s := r.status(); s.Key != wire.KeyExpiring {
		t.Errorf("with fewer than 30 days left the key is %s", s.Key)
	}
	renews(wire.APIKeyInput{}, made, gone)
	second := r.row().APIKeyPrefix
	if got := r.apiKeys(); second == first || slices.Contains(got, first) || !slices.Contains(got, second) || r.row().OldKeyPrefix != "" {
		t.Errorf("after the renewal of %s the server has the keys %q", first, got)
	}
	if s := r.status(); s.Key != wire.KeyOK || !s.KeyExpires.Equal(r.clock.Now().Add(keyLife)) || !s.RelaysFrom.Equal(r.clock.Now()) {
		t.Errorf("after the renewal the server is %+v, want a key for 90 days and the relay list of now", s)
	}

	// kept has a renewal fail, since a key that has to go stays, and the server's status say that another is due.
	kept := func(in wire.APIKeyInput, says, why string) {
		t.Helper()
		c := r.apply("apikey.renew", in)
		if c.State != core.StateFailed || !strings.HasPrefix(c.Error.Message, says) || !strings.Contains(c.Error.Message, why) {
			t.Errorf("the renewal ended %s: %+v", c.State, c.Error)
		}
		if s := r.status(); s.Key != wire.KeyExpiring || !s.KeyExpires.Equal(r.row().APIKeyExpires) {
			t.Errorf("while an older key is there the server is %+v", s)
		}
	}
	// fail has the next deletions of a key end without an answer or refused.
	fail := func(times int, err error) {
		r.setStep(func(step string) error {
			if strings.HasPrefix(step, "DELETE ") && times > 0 {
				times--
				return err
			}
			return nil
		})
	}
	const left = ", which could not be deleted the last time"
	fail(2, errSilent)
	kept(wire.APIKeyInput{Force: true}, wire.OlderKeyLeft, "does not answer")
	third, keys := r.row().APIKeyPrefix, len(r.docker.keys)
	kept(wire.APIKeyInput{Force: true}, "no other API key was made, since one that has to go is still there: ", "does not answer")
	if got := r.apiKeys(); r.row().APIKeyPrefix != third || r.row().OldKeyPrefix != second || len(r.docker.keys) != keys || !slices.Contains(got, second) || !slices.Contains(got, third) {
		t.Errorf("a renewal before the older key is gone made another: %+v, %q", r.row(), got)
	}
	fail(1, errors.New("database or disk is full (13)"))
	kept(wire.APIKeyInput{}, wire.OlderKeyLeft, "disk is full")
	renews(wire.APIKeyInput{Force: true}, made, "- the API key before the present one"+left, gone)
	if got := r.apiKeys(); slices.Contains(got, second) || slices.Contains(got, third) || r.row().OldKeyPrefix != "" || r.status().Key != wire.KeyOK {
		t.Errorf("the next renewal left the keys %q", got)
	}

	// The data of an older copy knows keys that were deleted since, and not the present one.
	old := r.docker.server()
	for range 2 {
		old.NewAPIKey(time.Hour)
	}
	if err := r.somebody().DeleteAPIKey(t.Context(), r.row().APIKeyPrefix); err != nil {
		t.Fatal(err)
	}
	if s := r.status(); s.Key != wire.KeyRefused {
		t.Fatalf("the server is %+v, want one that refuses the key", s)
	}
	const all = "- every other API key of the server"
	if p, err := r.plan("apikey.renew", wire.APIKeyInput{}); err != nil || text(p) != made+"\n"+all+", since it refuses the present one: its data may be an older copy\n" {
		t.Errorf("the plan for a refused key is %v\n%s", err, text(p))
	}
	fail(1, errors.New("database or disk is full (13)"))
	kept(wire.APIKeyInput{}, wire.OlderKeyLeft, "disk is full")
	if got := r.apiKeys(); len(got) != 2 || got[1] != r.row().APIKeyPrefix {
		t.Errorf("beside the one that the server did not delete it has %q, want the new one alone", got)
	}
	renews(wire.APIKeyInput{}, all+left)
	if got := r.apiKeys(); !slices.Equal(got, []string{r.row().APIKeyPrefix}) || r.status().Key != wire.KeyOK {
		t.Errorf("after the renewal of a refused key the server has %q", got)
	}

	r.exec("UPDATE headscale_server SET api_key_ct = x'78'")
	if s := r.status(); s.Key != wire.KeyRefused {
		t.Errorf("with a key that cannot be opened the server is %+v", s)
	}
	r.done("apikey.renew", wire.APIKeyInput{})
	if s := r.status(); s.Key != wire.KeyOK {
		t.Errorf("after its renewal the server is %+v", s)
	}
	if _, err := r.docker.StopContainer(t.Context(), containerName, 0); err != nil {
		t.Fatal(err)
	}
	_, err := r.plan("apikey.renew", wire.APIKeyInput{Force: true})
	refuses(t, "the renewal at a server that is stopped", err, errcode.HeadscaleNotReady, "the container is stopped")
	if r.count("SELECT count(*) FROM core_locks") != 0 {
		t.Error("a lock is held")
	}
}

// TestRenewalBeside: a renewal and a change of the container do not take back what the other one records.
func TestRenewalBeside(t *testing.T) {
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	// beside runs f once, while the change that comes to the next step waits.
	beside := func(step string, f func()) {
		first := true
		r.setStep(func(s string) error {
			if s == step && first {
				first = false
				f()
			}
			return nil
		})
	}
	before := r.row().APIKeyPrefix
	beside("read relays", func() { r.done("apikey.renew", wire.APIKeyInput{Force: true}) })
	r.done("server.restart", wire.RestartInput{})
	if s := r.row(); s.APIKeyPrefix == before || r.status().Key != wire.KeyOK {
		t.Errorf("a restart took back the key that was renewed meanwhile: %s", s.APIKeyPrefix)
	}
	beside("read relays", func() { r.done("relays.apply", wire.RelaysInput{Relays: []wire.Relay{home}}) })
	r.done("apikey.renew", wire.APIKeyInput{Force: true})
	r.goesBy(false, home)
	if s := r.status(); s.Key != wire.KeyOK {
		t.Errorf("after the renewal the server is %+v", s)
	}
	beside("make key", func() { r.done("server.restart", wire.RestartInput{}) })
	if c := r.apply("apikey.renew", wire.APIKeyInput{Force: true}); c.State != core.StateCompleted {
		t.Errorf("a renewal beside a restart ended %s: %+v", c.State, c.Error)
	}
	if err := r.somebody().Check(t.Context()); errors.Is(err, hsapi.ErrKeyRefused) {
		t.Error(err)
	}
}
