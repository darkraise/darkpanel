package wg

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func mustKey(t *testing.T, text string) Key {
	t.Helper()
	k, err := ParseKey(text)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func public(t *testing.T, private Key) Key {
	t.Helper()
	k, err := private.Public()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestKeys(t *testing.T) {
	seen := map[Key]bool{}
	for range 64 {
		k, err := NewPrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		if k[0]&7 != 0 || k[31]&128 != 0 || k[31]&64 == 0 {
			t.Fatalf("the ends %#x and %#x of a new key are not clamped", k[0], k[31])
		}
		if seen[k] {
			t.Fatal("the same key twice")
		}
		seen[k] = true
		if back := mustKey(t, k.Text()); back != k {
			t.Fatal("a key read back from its text is another one")
		}
	}
	// Bob's key pair in RFC 7748, section 6.1.
	var private, want Key
	for k, s := range map[*Key]string{
		&private: "5dab087e624a8a4b79e17f8b83800ee66f3bb1292618b6fd1c2f8b27ff88e0eb",
		&want:    "de9edb7d7b7dc1b4d35b61c2ece435373f8343c85b78674dadfc7e146f882b4f",
	} {
		if _, err := hex.Decode(k[:], []byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	if got := public(t, private); got != want {
		t.Errorf("public half = %x, want %x", got[:], want[:])
	}
}

func TestParseKeyRefuses(t *testing.T) {
	const good = "hSDwCYkwp1R0i33ctD73Wg2/Og0mOBr066SpjqqbTmo="
	mustKey(t, good)
	for name, text := range map[string]string{
		"nothing":                 "",
		"without padding":         strings.TrimSuffix(good, "="),
		"one character more":      good + "=",
		"16 bytes":                "hSDwCYkwp1R0i33ctD73Wg==",
		"hexadecimal":             "8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4",
		"base64 for addresses":    strings.Replace(good, "/", "_", 1),
		"bits after the last one": strings.Replace(good, "mo=", "mp=", 1),
		"a line break inside":     good[:20] + "\n" + good[21:],
		"zero":                    Key{}.Text(),
	} {
		k, err := ParseKey(text)
		if err == nil {
			t.Errorf("%s: %q was taken", name, text)
			continue
		}
		if k != (Key{}) || (len(text) > 8 && strings.Contains(err.Error(), text[:8])) {
			t.Errorf("%s: key %s, error %q; want neither to hold what was typed", name, k.Text(), err)
		}
	}
}

// TestKeyPrinted: a key that reaches a message by accident is not readable,
// alone or in a value that holds it.
func TestKeyPrinted(t *testing.T) {
	k, err := NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	forms := []string{k.Text(), hex.EncodeToString(k[:]), strings.ToUpper(hex.EncodeToString(k[:])),
		fmt.Sprintf("%d %d %d", k[1], k[2], k[3]), fmt.Sprintf("%d,%d,%d", k[1], k[2], k[3]), fmt.Sprintf("%#x, %#x, %#x", k[1], k[2], k[3])}
	hidden := func(what string, v any, text string) {
		for _, form := range forms {
			if strings.Contains(text, form) {
				t.Errorf("%s of %T shows the key", what, v)
			}
		}
	}
	c := Config{Name: "wg-office", PrivateKey: k, Peers: []Peer{{PublicKey: k}}, Changed: map[Key]bool{k: true}}
	for _, v := range []any{k, &k, c, &c, Device{PublicKey: k, Peers: c.Peers}, fmt.Errorf("set %v: %w", k, ErrNotFound)} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
			hidden(format, v, fmt.Sprintf(format, v))
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Error(err)
		}
		hidden("the JSON", v, string(b))
		var log bytes.Buffer
		slog.New(slog.NewJSONHandler(&log, nil)).Info("set", "value", v)
		slog.New(slog.NewTextHandler(&log, nil)).Info("set", "value", v)
		hidden("the log", v, log.String())
	}
	if b, err := json.Marshal(c.Peers[0]); err != nil || !strings.Contains(string(b), `"PublicKey":"[key]"`) {
		t.Errorf("a peer in JSON is %s, %v; want [key] in the place of its key", b, err)
	}
}
