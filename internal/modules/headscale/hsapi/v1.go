package hsapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

const (
	// callTime is more than the 10 seconds that the server waits for its database, so that it can still refuse the call.
	callTime  = 12 * time.Second
	maxAnswer = 4 << 20

	apiPath = "/api/v1/"
	// protocol is a version of Tailscale's protocol that the server speaks, without which it does not tell its public key.
	protocol = "152"

	keyPrefix = "hskey-api-"
)

// V1 speaks the interface of Headscale 0.29.
type V1 struct {
	base, key string
	dial      Dial
}

// New returns a client of the server at base, such as http://172.31.254.242:8080, that signs its calls with key.
func New(base, key string, dial Dial) *V1 { return &V1{base: base, key: key, dial: dial} }

// call sends one request on a connection of its own, straight to the server: it knows no proxy and follows no redirect,
// so that the key reaches nobody else.
func (c *V1) call(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("hsapi: encode the request: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	address := c.base + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return fmt.Errorf("hsapi: %s %s: %w", method, path, err)
	}
	if strings.HasPrefix(path, apiPath) {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	client := http.Client{
		Transport:     &http.Transport{DialContext: c.dial, DisableKeepAlives: true, MaxResponseHeaderBytes: 16 << 10},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	// A dial goes on after the request gave up, unless this ends it.
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("hsapi: %s %s: %w", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	switch {
	case err != nil:
		return fmt.Errorf("hsapi: %s %s: read the answer: %w", method, path, err)
	case len(answer) > maxAnswer:
		return fmt.Errorf("hsapi: %s %s: the answer is longer than %d MiB", method, path, maxAnswer>>20)
	case res.StatusCode == http.StatusUnauthorized:
		return ErrKeyRefused
	case res.StatusCode != http.StatusOK:
		return refusal(answer)
	case out == nil:
		return nil
	}
	return decode(answer, out)
}

// decode reads an answer of the server.
func decode(answer []byte, out any) error {
	if err := json.Unmarshal(answer, out); err != nil {
		return fmt.Errorf("hsapi: read the server's answer: %w", err)
	}
	return nil
}

// known are the server's own texts for what a person can do something about, the longer of two before its beginning.
var known = []struct {
	text   string
	code   errcode.Code
	detail string // "" for the server's text
}{
	{"node name is not unique", errcode.HeadscaleNameTaken, "another device has this name"},
	{"UNIQUE constraint failed", errcode.HeadscaleNameTaken, "another user has this name"},
	{"user not empty", errcode.HeadscaleInUse, "the user still has devices"},
	{"user not found", errcode.NotFound, "the server knows no such user"},
	{"node not found in registration cache", errcode.HeadscaleCodeUnknown, "the code is used up or older than 15 minutes; start the sign-in on the device again"},
	{"node not found", errcode.NotFound, "the server knows no such device"},
	{"node no longer exists", errcode.NotFound, "the server knows no such device"},
	{"requested tags", errcode.InvalidInput, ""},
}

// words are the server's own about a refusal.
type words string

func (w words) Error() string { return "hsapi: the server refused: " + string(w) }

// Is has Answered recognise them.
func (w words) Is(target error) bool { return target == errAnswered }

// refusal is what the server said instead of doing what it was asked. Most of its refusals have the status 500, so only
// the text tells them apart.
func refusal(answer []byte) error {
	var in struct{ Message string }
	_ = json.Unmarshal(answer, &in) // what is no JSON says nothing
	if strings.Contains(in.Message, "acl policy not found") {
		return ErrNoPolicy
	}
	text := Line(in.Message)
	if text == "" {
		text = "the server gave no reason"
	}
	said := words(text)
	for _, k := range known {
		if strings.Contains(in.Message, k.text) {
			if k.detail != "" {
				text = k.detail
			}
			return errcode.Wrap(k.code, said, text)
		}
	}
	return errcode.Wrap(errcode.HeadscaleRefused, said, text)
}

// Health asks whether the server serves.
func (c *V1) Health(ctx context.Context) error {
	return c.call(ctx, http.MethodGet, "/health", nil, nil, nil)
}

var (
	releaseForm   = lazyregexp.New(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$`)
	publicKeyForm = lazyregexp.New(`^mkey:[0-9a-f]{64}$`)
)

// checked is what a server says of itself, when that has the form it must have: it goes on to the controller and to
// people.
func (id Identity) checked() (Identity, error) {
	id.Version = strings.TrimPrefix(id.Version, "v")
	if !releaseForm.MatchString(id.Version) || !publicKeyForm.MatchString(id.PublicKey) {
		return Identity{}, errcode.Wrap(errcode.HeadscaleNotReady, errAnswered, "the server says something else of itself than its release and its public key")
	}
	return id, nil
}

// Identity asks for the server's release and its public key.
func (c *V1) Identity(ctx context.Context) (Identity, error) {
	var id Identity
	if err := c.call(ctx, http.MethodGet, "/key", url.Values{"v": {protocol}}, nil, &id); err != nil {
		return Identity{}, err
	}
	if err := c.call(ctx, http.MethodGet, "/version", nil, nil, &id); err != nil {
		return Identity{}, err
	}
	return id.checked()
}

// Check asks for as little as a call with the key can.
func (c *V1) Check(ctx context.Context) error {
	return c.call(ctx, http.MethodGet, apiPath+"health", nil, nil, nil)
}

// Users lists the users in the order they were made.
func (c *V1) Users(ctx context.Context) ([]User, error) {
	var out struct{ Users []User }
	err := c.call(ctx, http.MethodGet, apiPath+"user", nil, nil, &out)
	return out.Users, err
}

// CreateUser adds a user.
func (c *V1) CreateUser(ctx context.Context, name string) (User, error) {
	var out struct{ User User }
	err := c.call(ctx, http.MethodPost, apiPath+"user", nil, map[string]string{"name": name}, &out)
	return out.User, err
}

// DeleteUser deletes a user without devices, and the user's keys.
func (c *V1) DeleteUser(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, apiPath+"user/"+url.PathEscape(id), nil, nil, nil)
}

// nodeJSON is a device as the server writes it.
type nodeJSON struct {
	ID, Name, GivenName, NodeKey                  string
	IPAddresses, Tags                             []string
	User                                          *User
	LastSeen, Expiry                              *time.Time
	CreatedAt                                     time.Time
	Online                                        bool
	ApprovedRoutes, AvailableRoutes, SubnetRoutes []string
	PreAuthKey                                    struct{ Ephemeral bool } // that it signed in with, while the server has it
}

// moment is nil for the year 1 as well, which the server writes for a time that was never set.
func moment(t *time.Time) *time.Time {
	if t == nil || t.Year() <= 1 {
		return nil
	}
	return t
}

func (n nodeJSON) node() Node {
	out := Node{ID: n.ID, Name: n.GivenName, Hostname: n.Name, Tags: n.Tags, Addresses: n.IPAddresses, NodeKey: n.NodeKey, Online: n.Online,
		Ephemeral: n.PreAuthKey.Ephemeral,
		LastSeen:  moment(n.LastSeen), Expires: moment(n.Expiry), Offered: n.AvailableRoutes, Approved: n.ApprovedRoutes, Serving: n.SubnetRoutes,
		CreatedAt: n.CreatedAt}
	// The list gives every device with tags to a user that does not exist.
	if len(n.Tags) == 0 && n.User != nil {
		out.User = n.User.Name
	}
	return out
}

// Nodes lists the devices in the order they came.
func (c *V1) Nodes(ctx context.Context) ([]Node, error) {
	var out struct{ Nodes []nodeJSON }
	if err := c.call(ctx, http.MethodGet, apiPath+"node", nil, nil, &out); err != nil {
		return nil, err
	}
	nodes := make([]Node, len(out.Nodes))
	for i, n := range out.Nodes {
		nodes[i] = n.node()
	}
	return nodes, nil
}

// changeNode makes a call that answers the device it changed.
func (c *V1) changeNode(ctx context.Context, path string, query url.Values, in any) (Node, error) {
	var out struct{ Node nodeJSON }
	if err := c.call(ctx, http.MethodPost, apiPath+path, query, in, &out); err != nil {
		return Node{}, err
	}
	return out.Node.node(), nil
}

// Register lets a waiting device in.
func (c *V1) Register(ctx context.Context, code, user string) (Node, error) {
	return c.changeNode(ctx, "auth/register", nil, map[string]string{"authId": code, "user": user})
}

// RenameNode gives a device another name.
func (c *V1) RenameNode(ctx context.Context, id, name string) (Node, error) {
	return c.changeNode(ctx, "node/"+url.PathEscape(id)+"/rename/"+url.PathEscape(name), nil, nil)
}

// SetTags gives a device these tags, at least one, which take it from its user for good.
func (c *V1) SetTags(ctx context.Context, id string, tags []string) (Node, error) {
	return c.changeNode(ctx, "node/"+url.PathEscape(id)+"/tags", nil, map[string][]string{"tags": tags})
}

// SetRoutes approves these routes of a device.
func (c *V1) SetRoutes(ctx context.Context, id string, routes []string) (Node, error) {
	return c.changeNode(ctx, "node/"+url.PathEscape(id)+"/approve_routes", nil, map[string][]string{"routes": routes})
}

// SetExpiry sends the time in the address: the server ignores a body here and lets the device expire at once.
func (c *V1) SetExpiry(ctx context.Context, id string, at *time.Time) (Node, error) {
	query := url.Values{"disableExpiry": {"true"}}
	if at != nil {
		query = url.Values{"expiry": {at.UTC().Format(time.RFC3339Nano)}}
	}
	return c.changeNode(ctx, "node/"+url.PathEscape(id)+"/expire", query, nil)
}

// DeleteNode forgets a device and its addresses.
func (c *V1) DeleteNode(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, apiPath+"node/"+url.PathEscape(id), nil, nil, nil)
}

// keyJSON is a key as the server writes it, whole in the answer to its creation and with three stars after its prefix
// later.
type keyJSON struct {
	ID, Key                   string
	User                      *User
	Reusable, Ephemeral, Used bool
	Expiration, CreatedAt     time.Time
	ACLTags                   []string
}

func (k keyJSON) key() Key {
	const kind, prefix = "hskey-auth-", 12
	out := Key{ID: k.ID, Prefix: k.Key[:min(len(k.Key), len(kind)+prefix)], Tags: k.ACLTags, Reusable: k.Reusable, Ephemeral: k.Ephemeral, Used: k.Used,
		Expires: k.Expiration, CreatedAt: k.CreatedAt}
	if k.User != nil {
		out.User = k.User.Name
	}
	return out
}

// Keys lists the keys that sign devices in, in the order they were made.
func (c *V1) Keys(ctx context.Context) ([]Key, error) {
	var out struct{ PreAuthKeys []keyJSON }
	if err := c.call(ctx, http.MethodGet, apiPath+"preauthkey", nil, nil, &out); err != nil {
		return nil, err
	}
	keys := make([]Key, len(out.PreAuthKeys))
	for i, k := range out.PreAuthKeys {
		keys[i] = k.key()
	}
	return keys, nil
}

// CreateKey makes a key that signs devices in.
func (c *V1) CreateKey(ctx context.Context, k NewKey) (key Key, text string, err error) {
	in := map[string]any{"reusable": k.Reusable, "ephemeral": k.Ephemeral, "expiration": k.Expires.UTC(), "aclTags": k.Tags}
	if k.User != "" {
		in["user"] = k.User
	}
	var out struct{ PreAuthKey keyJSON }
	if err := c.call(ctx, http.MethodPost, apiPath+"preauthkey", nil, in, &out); err != nil {
		return Key{}, "", err
	}
	return out.PreAuthKey.key(), out.PreAuthKey.Key, nil
}

// DeleteKey deletes a key that signs devices in.
func (c *V1) DeleteKey(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, apiPath+"preauthkey", url.Values{"id": {id}}, nil, nil)
}

// Policy reads the stored policy.
func (c *V1) Policy(ctx context.Context) (Policy, error) {
	var out Policy
	err := c.call(ctx, http.MethodGet, apiPath+"policy", nil, nil, &out)
	return out, err
}

// invalid is a refusal of a policy: whatever the server says then is about the text, also that it does not find a user.
func invalid(err error) error {
	var said words
	if errors.As(err, &said) {
		return errcode.Wrap(errcode.HeadscalePolicyInvalid, said, string(said))
	}
	return err
}

// CheckPolicy has the server judge a policy without using it.
func (c *V1) CheckPolicy(ctx context.Context, text string) error {
	return invalid(c.call(ctx, http.MethodPost, apiPath+"policy/check", nil, map[string]string{"policy": text}, nil))
}

// SetPolicy puts a policy into effect and stores it.
func (c *V1) SetPolicy(ctx context.Context, text string) (Policy, error) {
	var out Policy
	err := invalid(c.call(ctx, http.MethodPut, apiPath+"policy", nil, map[string]string{"policy": text}, &out))
	return out, err
}

// APIKeys lists the keys to this interface.
func (c *V1) APIKeys(ctx context.Context) ([]APIKey, error) {
	var out struct {
		APIKeys []struct {
			Prefix     string
			Expiration time.Time
		}
	}
	if err := c.call(ctx, http.MethodGet, apiPath+"apikey", nil, nil, &out); err != nil {
		return nil, err
	}
	keys := make([]APIKey, len(out.APIKeys))
	for i, k := range out.APIKeys {
		// hskey-api-<prefix>-***, and <prefix>*** for one from before 0.28.
		prefix := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(k.Prefix, keyPrefix), "***"), "-")
		keys[i] = APIKey{Prefix: prefix, Expires: k.Expiration}
	}
	return keys, nil
}

// DeleteAPIKey deletes a key to this interface.
func (c *V1) DeleteAPIKey(ctx context.Context, prefix string) error {
	return c.call(ctx, http.MethodDelete, apiPath+"apikey/"+url.PathEscape(prefix), nil, nil, nil)
}
