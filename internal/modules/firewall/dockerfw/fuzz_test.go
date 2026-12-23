package dockerfw

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// fz7Head returns at most the first 64 bytes of b, for a failure message.
func fz7Head(b []byte) []byte { return b[:min(len(b), 64)] }

// fz7Terminated is b with the final newline WithBlock supplies.
func fz7Terminated(b []byte) []byte {
	if len(b) > 0 && b[len(b)-1] != '\n' {
		return append(bytes.Clone(b), '\n')
	}
	return b
}

// FuzzBlock feeds an arbitrary after.rules content and block to BlockOf,
// WithBlock and WithoutBlock: a file that BlockOf refuses is refused by both
// edits; WithBlock's output holds the block, ended by a newline, and setting
// the same block again changes nothing; WithoutBlock of it gives the file
// back, with the newline WithBlock supplies, when the file had no block, and
// WithoutBlock of the file when it had one (R74).
func FuzzBlock(f *testing.F) {
	names, err := filepath.Glob(filepath.Join("testdata", "capture", "*", "*", "files", "etc", "ufw", "after*.rules"))
	if err != nil {
		f.Fatal(err)
	}
	if len(names) == 0 {
		f.Fatal("no seed under testdata/capture")
	}
	for _, name := range names {
		file, err := os.ReadFile(name) //nolint:gosec // G304: a fixture under testdata/
		if err != nil {
			f.Fatal(err)
		}
		block, ok, err := BlockOf(file)
		if err != nil {
			f.Fatalf("%s: %v", name, err)
		}
		if !ok {
			block = []byte("*filter\n:DOCKER-USER - [0:0]\n-A DOCKER-USER -j RETURN\nCOMMIT\n")
		}
		f.Add(file, block)
	}
	f.Add([]byte(""), []byte(""))
	f.Add([]byte("a\nCOMMIT"), []byte("*filter\nCOMMIT"))
	f.Add([]byte("# BEGIN DARKPANEL docker\nx\n# END DARKPANEL docker"), []byte("y"))
	f.Add([]byte("# BEGIN DARKPANEL docker \nx\n# END DARKPANEL docker\n"), []byte("y\n"))
	f.Add([]byte("a\n"), []byte("# END DARKPANEL docker\n"))
	f.Fuzz(func(t *testing.T, file, block []byte) {
		_, had, scanErr := BlockOf(file)
		first, addErr := WithBlock(file, block)
		without, rmErr := WithoutBlock(file)
		if scanErr != nil {
			if addErr == nil || rmErr == nil {
				t.Fatalf("a file BlockOf refuses was edited: %q", fz7Head(file))
			}
			return
		}
		if rmErr != nil {
			t.Fatalf("WithoutBlock refused a file BlockOf accepts: %q: %v", fz7Head(file), rmErr)
		}
		if addErr != nil {
			return
		}
		got, ok, err := BlockOf(first)
		if err != nil || !ok || !bytes.Equal(got, fz7Terminated(block)) {
			t.Fatalf("BlockOf(WithBlock(%q, %q)) = %q, %v, %v", fz7Head(file), fz7Head(block), fz7Head(got), ok, err)
		}
		if again, err := WithBlock(first, block); err != nil || !bytes.Equal(again, first) {
			t.Fatalf("WithBlock is not idempotent for %q: %v", fz7Head(file), err)
		}
		want := without
		if !had {
			want = fz7Terminated(file)
		}
		if back, err := WithoutBlock(first); err != nil || !bytes.Equal(back, want) {
			t.Fatalf("WithoutBlock(WithBlock(%q, %q)) = %q, %v", fz7Head(file), fz7Head(block), fz7Head(back), err)
		}
	})
}

// fzDaemonErrors are all that the reader and the editor of daemon.json say
// about a file they refuse.
var fzDaemonErrors = regexp.MustCompile(`^(line [0-9]+ (is not valid JSON|repeats a key)` +
	`|it (is not UTF-8|starts with a byte order mark|does not hold one JSON object|sets "firewall-backend" already)` +
	`|"(firewall-backend|iptables|ip6tables|ip-forward|allow-direct-routing)" has a value that Docker does not know)$`)

// FuzzDaemonBackend feeds arbitrary files to the reader and the editor of
// daemon.json: what PinBackend puts in, UnpinBackend takes out again to the
// same bytes; what either leaves is JSON with every other setting as it was;
// and no error repeats a part of the file.
func FuzzDaemonBackend(f *testing.F) {
	for _, file := range []string{
		"", "\r\n", "{}", "{\n}\n", "null", "\ufeff{}", "{\n  \"debug\": true,\n  \"dns\": [\"192.0.2.53\"]\n}\n", "{\r\n\t\"a\": {\"b\": []}\r\n}",
		"{\n  \"firewall-backend\": \"iptables\"\n}\n\n", `{"a": 1 , "firewall-backend" : "iptables" , "b": 2}`, `{"a": "\"}", "firewall-backend": "iptables"}`,
		`{"firewall-backend": "iptables", "firewall-backend": "nftables"}`, `{"a": 1, "\u0061": 2, "firewall-backend": ""}`,
		`{"iptables": false, "ip6tables": "x", "ip-forward": null}`, "{\n  \"firewall-backend\": \"iptables\"\n}\n}",
	} {
		f.Add([]byte(file))
	}
	f.Fuzz(func(t *testing.T, file []byte) {
		settings := func(data []byte) map[string]string {
			out := map[string]string{}
			if blank(data) {
				return out
			}
			var all map[string]json.RawMessage
			if err := json.Unmarshal(data, &all); err != nil {
				t.Fatalf("%q became %q: %v", file, data, err)
			}
			for key, value := range all {
				out[key] = string(value)
			}
			return out
		}
		refused := func(what string, err error) bool {
			if err != nil && !fzDaemonErrors.MatchString(err.Error()) {
				t.Fatalf("%s(%q) fails with %q", what, file, err)
			}
			return err != nil
		}

		if o, err := ReadDaemon(file); !refused("ReadDaemon", err) && o.Backend != nil && *o.Backend != "" && *o.Backend != BackendIPTables && *o.Backend != BackendNFTables {
			t.Fatalf("ReadDaemon(%q) names the backend %q", file, *o.Backend)
		}
		if pinned, err := PinBackend(file); !refused("PinBackend", err) {
			if back, err := UnpinBackend(pinned); err != nil || !bytes.Equal(back, file) {
				t.Fatalf("%q becomes %q and then %q, %v", file, pinned, back, err)
			}
			want := settings(file)
			want[backendKey] = `"iptables"`
			if got := settings(pinned); !maps.Equal(got, want) || !json.Valid(pinned) {
				t.Fatalf("%q becomes %q", file, pinned)
			}
			if again, err := PinBackend(pinned); err == nil {
				t.Fatalf("%q, which has the setting, becomes %q", pinned, again)
			}
		}
		if left, err := UnpinBackend(file); !refused("UnpinBackend", err) && !bytes.Equal(left, file) {
			want := settings(file)
			if want[backendKey] != `"iptables"` {
				t.Fatalf("%q, which is not our setting, becomes %q", file, left)
			}
			delete(want, backendKey)
			if !maps.Equal(settings(left), want) {
				t.Fatalf("%q becomes %q", file, left)
			}
		}
	})
}
