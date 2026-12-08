package stacks

import (
	"fmt"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// parseEnv reads a .env file by the rule Compose applies to a single-quoted
// value: the value runs to the next quote that no backslash precedes and is
// taken as it is written, with no interpolation and no escape.
func parseEnv(t *testing.T, file []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	src := string(file)
	for src != "" {
		name, rest, ok := strings.Cut(src, "='")
		if !ok || !envNamePattern.MatchString(name) {
			t.Fatalf("no NAME=' at %q", src)
		}
		end := -1
		for i := 0; i < len(rest); i++ {
			if rest[i] == '\'' && (i == 0 || rest[i-1] != '\\') {
				end = i
				break
			}
		}
		if end < 0 || !strings.HasPrefix(rest[end+1:], "\n") {
			t.Fatalf("the value of %s does not end in a quote and a newline: %q", name, rest)
		}
		if _, twice := out[name]; twice {
			t.Fatalf("%s is written twice", name)
		}
		out[name], src = rest[:end], rest[end+2:]
	}
	return out
}

func TestEncodeEnvRoundTrip(t *testing.T) {
	m := module{d: deps{treeDir: "/var/lib/darkpanel-data/stacks"}}
	values := map[string]string{
		"DOLLAR": "a$b", "HASH": "#x", "QUOTED": `say "hi"`, "WORDS": "two words", "_under": `mid\dle \n ${HOME}`,
		"EMPTY": "", "CR": "a\rb", "Z9": "  kept  ",
	}
	if err := checkEnv(values); err != nil {
		t.Fatalf("checkEnv refuses values a .env file carries: %v", err)
	}
	file, err := m.envFile("shop", values)
	if err != nil {
		t.Fatal(err)
	}
	got := parseEnv(t, file)
	if got[dataEnv] != "/var/lib/darkpanel-data/stacks/shop/data" {
		t.Errorf("%s = %q, want the stack's data directory", dataEnv, got[dataEnv])
	}
	delete(got, dataEnv)
	if fmt.Sprint(got) != fmt.Sprint(values) {
		t.Errorf("the file reads back as %q, want %q", got, values)
	}
	for _, line := range []string{"DOLLAR='a$b'\n", "HASH='#x'\n", "QUOTED='say \"hi\"'\n", "WORDS='two words'\n"} {
		if !strings.Contains(string(file), line) {
			t.Errorf("the file has no line %q:\n%s", line, file)
		}
	}
	if again, err := m.envFile("shop", values); err != nil || string(again) != string(file) {
		t.Errorf("a second encoding differs (%v): the lines are not in a fixed order", err)
	}
	if file, err := m.envFile("shop", nil); err != nil || string(file) != dataEnv+"='/var/lib/darkpanel-data/stacks/shop/data'\n" {
		t.Errorf("without values the file is %q (%v), want the data directory alone", file, err)
	}

	t.Run("unencodable", func(t *testing.T) {
		for what, v := range map[string]string{
			"a single quote": "it's", "a newline": "a\nb", "a NUL byte": "a\x00b", "a trailing backslash": `ends\`,
		} {
			for _, encode := range map[string]func() error{
				"checkEnv":  func() error { return checkEnv(map[string]string{"SECRET_NAME": v}) },
				"EncodeEnv": func() error { _, err := EncodeEnv(map[string]string{"SECRET_NAME": v}); return err },
			} {
				err := encode()
				e := errcode.From(err)
				if err == nil || e.Code != errcode.StacksEnvUnencodable {
					t.Errorf("%s: %v, want %s", what, err, errcode.StacksEnvUnencodable)
					continue
				}
				if !strings.Contains(e.Detail, "SECRET_NAME") || strings.Contains(err.Error(), v) || len(e.Fields) != 1 ||
					strings.Contains(e.Fields[0].Message, v) {
					t.Errorf("%s: the refusal %q (%+v) must name the key and never the value", what, e.Detail, e.Fields)
				}
			}
		}
		if _, err := EncodeEnv(map[string]string{"OK": `mid\dle`}); err != nil {
			t.Errorf("a backslash inside a value is refused: %v", err)
		}
	})

	t.Run("names", func(t *testing.T) {
		for _, name := range []string{"DARKPANEL_X", "DARKPANEL_STACK_DATA", "1A", "", "A-B", "A B", "A=B", "Ä"} {
			err := checkEnv(map[string]string{name: "v"})
			if e := errcode.From(err); err == nil || e.Code != errcode.InvalidInput {
				t.Errorf("checkEnv accepts the name %q: %v", name, err)
			}
		}
		for _, name := range []string{"1A", "", "A-B", "A'B", "A\nB"} {
			if _, err := EncodeEnv(map[string]string{name: "v"}); err == nil {
				t.Errorf("EncodeEnv writes the name %q", name)
			}
		}
		if err := checkEnv(map[string]string{"darkpanel_x": "v", "_DARKPANEL_X": "v", "A1_b": "v"}); err != nil {
			t.Errorf("checkEnv refuses names outside the reserved prefix: %v", err)
		}
	})

	t.Run("limits", func(t *testing.T) {
		pairs := map[string]string{}
		for i := range maxEnvPairs {
			pairs[fmt.Sprintf("N%d", i)] = "v"
		}
		if err := checkEnv(pairs); err != nil {
			t.Errorf("%d pairs are refused: %v", maxEnvPairs, err)
		}
		pairs["ONE_MORE"] = "v"
		if e := errcode.From(checkEnv(pairs)); e.Code != errcode.InvalidInput {
			t.Errorf("%d pairs: %+v, want invalid input", len(pairs), e)
		}
		fits := map[string]string{"A": strings.Repeat("x", maxEnvBytes-1)}
		if err := checkEnv(fits); err != nil {
			t.Errorf("%d bytes are refused: %v", maxEnvBytes, err)
		}
		if e := errcode.From(checkEnv(map[string]string{"A": strings.Repeat("x", 65<<10)})); e.Code != errcode.InvalidInput {
			t.Errorf("65 KiB: %+v, want invalid input", e)
		}
		if e := errcode.From(checkEnv(map[string]string{"A": strings.Repeat("x", maxEnvBytes)})); e.Code != errcode.InvalidInput {
			t.Errorf("one byte over the limit: %+v, want invalid input", e)
		}
	})
}
