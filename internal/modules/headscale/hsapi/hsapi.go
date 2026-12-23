// Package hsapi is what the headscale module asks of a running Headscale server.
package hsapi

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// API has one method for each call the module makes. An error for which Answered is true is the server's own refusal. It
// may go by what it refused all the same, until it restarts: it changes a device that it knows, and its policy, before
// it stores the change, and refuses that when it cannot store it. After any other error nobody knows what became of the
// call.
type API interface {
	// Health is nil once the server is ready to serve, and Identity what it says of itself to anybody. Neither is sent
	// the key.
	Health(ctx context.Context) error
	Identity(ctx context.Context) (Identity, error)

	// Check answers ErrKeyRefused, as every call below does, when the server does not accept the key.
	Check(ctx context.Context) error

	Users(ctx context.Context) ([]User, error)
	CreateUser(ctx context.Context, name string) (User, error)
	DeleteUser(ctx context.Context, id string) error

	Nodes(ctx context.Context) ([]Node, error)
	// Register lets the device in that waits under code, for the user of that name.
	Register(ctx context.Context, code, user string) (Node, error)
	RenameNode(ctx context.Context, id, name string) (Node, error)
	SetTags(ctx context.Context, id string, tags []string) (Node, error)
	// SetRoutes approves these routes and no other.
	SetRoutes(ctx context.Context, id string, routes []string) (Node, error)
	// SetExpiry sets when a device has to sign in again; nil is never.
	SetExpiry(ctx context.Context, id string, at *time.Time) (Node, error)
	DeleteNode(ctx context.Context, id string) error

	Keys(ctx context.Context) ([]Key, error)
	// CreateKey is the one call that answers the text of a key.
	CreateKey(ctx context.Context, k NewKey) (key Key, text string, err error)
	// DeleteKey does not fail for a key that is not there.
	DeleteKey(ctx context.Context, id string) error

	// Policy answers ErrNoPolicy until the first one is stored.
	Policy(ctx context.Context) (Policy, error)
	CheckPolicy(ctx context.Context, text string) error
	SetPolicy(ctx context.Context, text string) (Policy, error)

	APIKeys(ctx context.Context) ([]APIKey, error)
	DeleteAPIKey(ctx context.Context, prefix string) error
}

// Dial opens the connection of one call.
type Dial func(ctx context.Context, network, address string) (net.Conn, error)

// Identity is what tells a server apart from every other.
type Identity struct {
	Version   string // the release, such as "0.29.9"
	PublicKey string // "mkey:" and 64 hexadecimal digits
}

// User owns laptops and phones.
type User struct {
	ID, Name  string
	CreatedAt time.Time
}

// Node is a device. It belongs to a user or has tags, never both.
type Node struct {
	ID, Name  string
	Hostname  string // the name it gives itself
	User      string // the user's name
	Tags      []string
	Addresses []string
	NodeKey   string // public; another one after each sign-in
	Online    bool
	Ephemeral bool // the server removes it once it has been offline for a while
	LastSeen  *time.Time
	Expires   *time.Time // nil for never
	Offered   []string   // the routes it offers
	Approved  []string   // those that an admin approved, offered or not
	Serving   []string   // those that others use it for now
	CreatedAt time.Time
}

// Key signs devices in, for a user or with tags.
type Key struct {
	ID        string
	Prefix    string // its first characters, by which a person tells it apart
	User      string
	Tags      []string
	Reusable  bool
	Ephemeral bool
	Used      bool
	Expires   time.Time
	CreatedAt time.Time
}

// NewKey is a key to be made, for a user or with tags.
type NewKey struct {
	User      string // the user's id
	Tags      []string
	Reusable  bool
	Ephemeral bool
	Expires   time.Time
}

// Policy is the access policy, as HuJSON with its comments.
type Policy struct {
	Text      string    `json:"policy"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// APIKey is a key to this interface, without its text.
type APIKey struct {
	Prefix  string // names it
	Expires time.Time
}

// errAnswered marks an error that the server itself gave.
var errAnswered = errors.New("hsapi: the server's own answer")

// Answered reports whether err is a refusal of the server, and not a call without an answer.
func Answered(err error) bool { return errors.Is(err, errAnswered) }

// Refusals that a caller tells apart.
var (
	ErrKeyRefused = errcode.Wrap(errcode.HeadscaleNotReady, errAnswered, "the server does not accept the API key that Darkpanel holds")
	ErrNoPolicy   = errcode.Wrap(errcode.HeadscaleRefused, errAnswered, "the server holds no access policy")
)

// maxLine is how much of a text of the server a person is shown, in characters.
const maxLine = 300

// Line is a text that the server wrote as one line without control characters, cut to 300 characters.
func Line(s string) string {
	s = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(s, "?"), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if r := []rune(s); len(r) > maxLine {
		s = string(r[:maxLine-1]) + "…"
	}
	return s
}
