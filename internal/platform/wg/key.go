package wg

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"

	"golang.org/x/sys/unix"
)

// Key is a private or a public key. Only Text shows it. Printed, logged or
// encoded in any other way it gives "[key]", so a private key reaches a log only
// on purpose. The exception is a key in an unexported field: fmt prints that
// field's bytes without asking the key, so keep one in an exported field.
type Key [unix.WG_KEY_LEN]byte

// keyText is how many characters a key has as text.
const keyText = 44

// errKey does not say what was typed, because that may be a private key.
var errKey = errors.New("a WireGuard key is 32 bytes in base64, 44 characters with the = at the end")

// NewPrivateKey makes a private key. It is clamped, as the kernel keeps it: the
// kernel compares the key it is given with the one it has, so any other form
// would look new each time and end every session.
func NewPrivateKey() (Key, error) {
	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return Key{}, fmt.Errorf("wg: make a key: %w", err)
	}
	k := Key(private.Bytes())
	k[0] &= 248
	k[31] = k[31]&127 | 64
	return k, nil
}

// ParseKey reads a key as wg prints it. A key of zeros is none.
func ParseKey(s string) (Key, error) {
	// The decoder passes over line breaks, so the length is checked first.
	if len(s) != keyText {
		return Key{}, errKey
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != len(Key{}) || Key(b) == (Key{}) {
		return Key{}, errKey
	}
	return Key(b), nil
}

// Public is the public half of a private key.
func (k Key) Public() (Key, error) {
	private, err := ecdh.X25519().NewPrivateKey(k[:])
	if err != nil {
		return Key{}, fmt.Errorf("wg: public half of a key: %w", err)
	}
	return Key(private.PublicKey().Bytes()), nil
}

// Text is the key as wg prints it.
func (k Key) Text() string { return base64.StdEncoding.EncodeToString(k[:]) }

func (k Key) String() string { return "[key]" }

// Format keeps the bytes back for every verb, also those that String does not
// serve.
func (k Key) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, k.String()) }

// MarshalText keeps the bytes back from JSON, in which slog may write a value.
func (k Key) MarshalText() ([]byte, error) { return []byte(k.String()), nil }
