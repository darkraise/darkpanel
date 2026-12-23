// Package hsapitest holds what the headscale module relies on to a server: the one of the module's own tests, and the
// pinned release.
package hsapitest

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
)

const policy = `// A comment.
{
	"tagOwners": {"tag:server": [], "tag:web": []},
	"nodeAttrs": [{"target": ["autogroup:member", "autogroup:tagged"], "attr": ["cache-network-maps"]}],
}
`

// Run asks the server at base, with an API key of it, everything the module asks. The server has to be a new one: Run
// adds users and devices and stores a policy.
func Run(t *testing.T, base, key string) {
	ctx := t.Context()
	var dialer net.Dialer
	api := hsapi.New(base, key, dialer.DialContext)
	r := run{t: t, api: api, base: base, key: key}

	if err := api.Health(ctx); err != nil {
		t.Fatalf("the server is not healthy: %v", err)
	}
	if id, err := api.Identity(ctx); err != nil || !regexp.MustCompile(`^0\.29\.\d+$`).MatchString(id.Version) ||
		!regexp.MustCompile(`^mkey:[0-9a-f]{64}$`).MatchString(id.PublicKey) {
		t.Errorf("identity %+v, %v", id, err)
	}
	if err := api.Check(ctx); err != nil {
		t.Fatalf("the server does not accept the key: %v", err)
	}
	other := "hskey-api-" + strings.Repeat("a", 12) + "-" + strings.Repeat("a", 64)
	if err := hsapi.New(base, other, dialer.DialContext).Check(ctx); !errors.Is(err, hsapi.ErrKeyRefused) || !hsapi.Answered(err) {
		t.Errorf("with a key the server does not know: %v, want ErrKeyRefused", err)
	}
	if err := hsapi.New("http://127.0.0.1:1", key, dialer.DialContext).Check(ctx); err == nil || hsapi.Answered(err) {
		t.Errorf("without a server: %v, want an error that is no answer", err)
	}
	r.policy()
	r.users()
	r.nodes()
	r.keys()
	r.apiKeys()
}

type run struct {
	t         *testing.T
	api       hsapi.API
	base, key string
}

// refused checks that err is the server's own answer with this code, told in these words when there are any.
func (r run) refused(what string, err error, code errcode.Code, words string) {
	r.t.Helper()
	if coded := errcode.From(err); err == nil || !hsapi.Answered(err) || coded.Code != code || !strings.Contains(coded.Detail, words) {
		r.t.Errorf("%s: %v, want the answer %s with %q", what, err, code, words)
	}
}

func (r run) policy() {
	ctx, t := r.t.Context(), r.t
	if _, err := r.api.Policy(ctx); !errors.Is(err, hsapi.ErrNoPolicy) {
		t.Errorf("before a policy is stored: %v, want ErrNoPolicy", err)
	}
	const unknown = `{"derpMap": {}}`
	r.refused("the check of a policy with an unknown section", r.api.CheckPolicy(ctx, unknown), errcode.HeadscalePolicyInvalid, "derpMap")
	_, err := r.api.SetPolicy(ctx, unknown)
	r.refused("such a policy", err, errcode.HeadscalePolicyInvalid, "derpMap")
	if err := r.api.CheckPolicy(ctx, policy); err != nil {
		t.Errorf("the check of a good policy: %v", err)
	}
	set, err := r.api.SetPolicy(ctx, policy)
	if err != nil {
		t.Fatalf("a good policy: %v", err)
	}
	if got, err := r.api.Policy(ctx); err != nil || got.Text != policy || got != set || time.Since(got.UpdatedAt).Abs() > time.Hour {
		t.Errorf("the stored policy is %+v, %v, want the text with its comment, as the change answered it: %+v", got, err, set)
	}
}

func (r run) users() {
	ctx, t := r.t.Context(), r.t
	alice, err := r.api.CreateUser(ctx, "alice")
	if err != nil || alice.ID == "" || alice.Name != "alice" || time.Since(alice.CreatedAt).Abs() > time.Hour {
		t.Fatalf("the new user is %+v, %v", alice, err)
	}
	_, err = r.api.CreateUser(ctx, "alice")
	r.refused("a second user of that name", err, errcode.HeadscaleNameTaken, "")
	bob, err := r.api.CreateUser(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := r.api.Users(ctx); err != nil || !slices.Equal(got, []hsapi.User{alice, bob}) {
		t.Errorf("the users are %+v, %v, want alice and bob", got, err)
	}
	if err := r.api.DeleteUser(ctx, bob.ID); err != nil {
		t.Errorf("bob cannot be deleted: %v", err)
	}
	r.refused("deleting bob again", r.api.DeleteUser(ctx, bob.ID), errcode.NotFound, "")
}

// waiting has a device wait for its admission and returns the code it shows.
func (r run) waiting(name string, routes ...string) string {
	r.t.Helper()
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	code := "hskey-authreq-" + hex.EncodeToString(b)
	body, err := json.Marshal(map[string]any{"user": "alice", "key": code, "name": name, "routes": routes})
	if err != nil {
		r.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(r.t.Context(), http.MethodPost, r.base+"/api/v1/debug/node", bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+r.key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		r.t.Fatalf("no device waits: %s", res.Status)
	}
	return code
}

func (r run) nodes() {
	ctx, t := r.t.Context(), r.t
	code := r.waiting("laptop")
	_, err := r.api.Register(ctx, code, "nobody")
	r.refused("a device for an unknown user", err, errcode.NotFound, "user")
	laptop, err := r.api.Register(ctx, code, "alice")
	if err != nil || laptop.Name != "laptop" || laptop.Hostname != "laptop" || laptop.User != "alice" || len(laptop.Tags) != 0 ||
		len(laptop.Addresses) != 2 || !strings.HasPrefix(laptop.NodeKey, "nodekey:") || laptop.Online || laptop.Expires != nil {
		t.Fatalf("the new device is %+v, %v", laptop, err)
	}
	_, err = r.api.Register(ctx, code, "alice")
	r.refused("a used code", err, errcode.HeadscaleCodeUnknown, "")
	phone, err := r.api.Register(ctx, r.waiting("phone"), "alice")
	if err != nil {
		t.Fatal(err)
	}
	users, err := r.api.Users(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.refused("deleting a user with devices", r.api.DeleteUser(ctx, users[0].ID), errcode.HeadscaleInUse, "")

	const nobody = "4711"
	_, err = r.api.RenameNode(ctx, nobody, "x")
	r.refused("a name for an unknown device", err, errcode.NotFound, "device")
	_, err = r.api.RenameNode(ctx, laptop.ID, "phone")
	r.refused("the name of another device", err, errcode.HeadscaleNameTaken, "")
	if got, err := r.api.RenameNode(ctx, laptop.ID, "web-1"); err != nil || got.Name != "web-1" || got.Hostname != "laptop" {
		t.Errorf("the renamed device is %+v, %v", got, err)
	}

	// Without a time in the address the server lets a device expire at once, so nil shows that never got there.
	at := time.Now().Add(48 * time.Hour).Round(0).UTC()
	if got, err := r.api.SetExpiry(ctx, laptop.ID, &at); err != nil || got.Expires == nil || !got.Expires.Equal(at) {
		t.Errorf("the device expires at %v, %v, want %v", got.Expires, err, at)
	}
	if got, err := r.api.SetExpiry(ctx, laptop.ID, nil); err != nil || got.Expires != nil {
		t.Errorf("the device expires at %v, %v, want never", got.Expires, err)
	}
	past := time.Now().Add(-time.Minute).Truncate(time.Second).UTC()
	if got, err := r.api.SetExpiry(ctx, phone.ID, &past); err != nil || got.Expires == nil || !got.Expires.Equal(past) {
		t.Errorf("the device that was signed out expires at %v, %v, want %v", got.Expires, err, past)
	}
	_, err = r.api.SetExpiry(ctx, nobody, nil)
	r.refused("an expiry for an unknown device", err, errcode.NotFound, "device")

	if got, err := r.api.SetRoutes(ctx, laptop.ID, []string{"10.0.0.0/24", "0.0.0.0/0"}); err != nil ||
		!slices.Equal(got.Approved, []string{"0.0.0.0/0", "10.0.0.0/24", "::/0"}) {
		t.Errorf("the approved routes are %q, %v, want the three, for the two of the internet go together", got.Approved, err)
	}
	if got, err := r.api.SetRoutes(ctx, laptop.ID, nil); err != nil || len(got.Approved) != 0 {
		t.Errorf("the approved routes are %q, %v, want none", got.Approved, err)
	}
	_, err = r.api.SetRoutes(ctx, nobody, nil)
	r.refused("routes of an unknown device", err, errcode.NotFound, "device")

	_, err = r.api.SetTags(ctx, laptop.ID, []string{"tag:nobody"})
	r.refused("a tag that the policy does not name", err, errcode.InvalidInput, "tag:nobody")
	_, err = r.api.SetTags(ctx, nobody, []string{"tag:web"})
	r.refused("a tag for an unknown device", err, errcode.NotFound, "device")
	if got, err := r.api.SetTags(ctx, laptop.ID, []string{"tag:web", "tag:server"}); err != nil || got.User != "" ||
		!slices.Equal(got.Tags, []string{"tag:server", "tag:web"}) {
		t.Errorf("the device with tags is %+v, %v, want one without a user", got, err)
	}
	got, err := r.api.Nodes(ctx)
	if err != nil || len(got) != 2 || got[0].ID != laptop.ID || got[0].Name != "web-1" || got[0].User != "" || len(got[0].Tags) != 2 ||
		got[1].ID != phone.ID || got[1].User != "alice" || got[1].NodeKey != phone.NodeKey {
		t.Errorf("the devices are %+v, %v, want web-1 with two tags and alice's phone", got, err)
	} else if !got[0].CreatedAt.Equal(laptop.CreatedAt) || !got[1].CreatedAt.Equal(phone.CreatedAt) || got[1].Expires == nil || !got[1].Expires.Equal(past) {
		t.Errorf("the list has other times than the answers: %+v, want %v, %v and %v", got, laptop.CreatedAt, phone.CreatedAt, past)
	}
	for _, id := range []string{laptop.ID, phone.ID} {
		if err := r.api.DeleteNode(ctx, id); err != nil {
			t.Errorf("a device cannot be deleted: %v", err)
		}
	}
	r.refused("deleting a device again", r.api.DeleteNode(ctx, laptop.ID), errcode.NotFound, "device")
	if got, err := r.api.Nodes(ctx); err != nil || len(got) != 0 {
		t.Errorf("the devices are %+v, %v, want none", got, err)
	}
}

func (r run) keys() {
	ctx, t := r.t.Context(), r.t
	users, err := r.api.Users(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The digits below the second are kept, so that a key can be found by them.
	expires := time.Now().Add(time.Hour).Truncate(time.Second).Add(123456789).UTC()
	tagged, text, err := r.api.CreateKey(ctx, hsapi.NewKey{Tags: []string{"tag:server"}, Expires: expires})
	if err != nil || !regexp.MustCompile(`^hskey-auth-[A-Za-z0-9_-]{12}-[A-Za-z0-9_-]{64}$`).MatchString(text) ||
		len(tagged.Prefix) != len("hskey-auth-")+12 || !strings.HasPrefix(text, tagged.Prefix) || tagged.User != "" || !slices.Equal(tagged.Tags, []string{"tag:server"}) ||
		tagged.Reusable || tagged.Ephemeral || tagged.Used || !tagged.Expires.Equal(expires) {
		t.Fatalf("the new key is %+v, %v", tagged, err)
	}
	owned, _, err := r.api.CreateKey(ctx, hsapi.NewKey{User: users[0].ID, Reusable: true, Ephemeral: true, Expires: expires})
	if err != nil || owned.User != "alice" || !owned.Reusable || !owned.Ephemeral || len(owned.Tags) != 0 {
		t.Fatalf("the user's key is %+v, %v", owned, err)
	}
	_, _, err = r.api.CreateKey(ctx, hsapi.NewKey{User: "4711", Expires: expires})
	r.refused("a key for an unknown user", err, errcode.NotFound, "user")
	_, _, err = r.api.CreateKey(ctx, hsapi.NewKey{Expires: expires})
	r.refused("a key for nobody", err, errcode.HeadscaleRefused, "tagged or owned")
	got, err := r.api.Keys(ctx)
	if err != nil || len(got) != 2 || got[0].ID != tagged.ID || got[0].Prefix != tagged.Prefix || !got[0].Expires.Equal(expires) || got[1].ID != owned.ID {
		t.Errorf("the keys are %+v, %v, want the two", got, err)
	}
	for _, id := range []string{tagged.ID, owned.ID, tagged.ID} {
		if err := r.api.DeleteKey(ctx, id); err != nil {
			t.Errorf("a key cannot be deleted, or not twice: %v", err)
		}
	}
	if got, err := r.api.Keys(ctx); err != nil || len(got) != 0 {
		t.Errorf("the keys are %+v, %v, want none", got, err)
	}
}

func (r run) apiKeys() {
	ctx, t := r.t.Context(), r.t
	mine := strings.TrimPrefix(r.key, "hskey-api-")[:12]
	keys, err := r.api.APIKeys(ctx)
	if err != nil || !slices.ContainsFunc(keys, func(k hsapi.APIKey) bool { return k.Prefix == mine && k.Expires.After(time.Now()) }) {
		t.Errorf("the API keys are %+v, %v, want the one in use among them", keys, err)
	}
	r.refused("deleting an unknown API key", r.api.DeleteAPIKey(ctx, "aaaaaaaaaaaa"), errcode.HeadscaleRefused, "")
	// The last call, since the key is gone after it.
	if err := r.api.DeleteAPIKey(ctx, mine); err != nil {
		t.Errorf("an API key cannot be deleted: %v", err)
	}
	if err := r.api.Check(ctx); !errors.Is(err, hsapi.ErrKeyRefused) {
		t.Errorf("with the deleted key: %v, want ErrKeyRefused", err)
	}
}
