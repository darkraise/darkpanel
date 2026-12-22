package facts

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/schema"
)

// answer is what the read answers to in, by the JSON key of each part.
func answer(t *testing.T, in Input) (Facts, map[string]json.RawMessage) {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	def := Action()
	if err := schema.NewValidator().ValidateInput(def, raw); err != nil {
		t.Fatal(err)
	}
	out, err := def.Handler.Read(context.Background(), core.Env{}, raw)
	if err != nil {
		t.Fatal(err)
	}
	var f Facts
	keys := map[string]json.RawMessage{}
	if err := json.Unmarshal(out, &f); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &keys); err != nil {
		t.Fatal(err)
	}
	return f, keys
}

// The controller tells a part an agent does not know by its absent key, and
// reads the reason of a missing one from failed by the same name.
func TestPartsAreTheKeysOfFacts(t *testing.T) {
	_, keys := answer(t, Input{})
	for _, key := range []string{"failed", "cut"} {
		if _, ok := keys[key]; !ok {
			t.Errorf("the facts have no key %s", key)
		}
		delete(keys, key)
	}
	if got, want := slices.Sorted(maps.Keys(keys)), slices.Sorted(slices.Values(Parts())); !slices.Equal(got, want) {
		t.Errorf("the facts have the keys %q, want one for each of the parts %q", got, want)
	}
	lists := []string{PartAccounts, PartSudo, PartPackages, PartListeners, PartFiles, PartSecrets, PartSysctls}
	for _, part := range Parts() {
		want := "null"
		if slices.Contains(lists, part) {
			want = "[]"
		}
		if got := string(keys[part]); got != want {
			t.Errorf("%s without a value is %s, want %s", part, got, want)
		}
	}
}

// A part that was not read says so; the exposure only when it was asked for.
func TestUnreadPartsAreNamed(t *testing.T) {
	for _, asked := range []bool{false, true} {
		f, _ := answer(t, Input{Exposure: asked})
		var got []string
		for _, g := range f.Failed {
			if g.Reason == "" || g.Partly {
				t.Errorf("gap %+v, want a reason and nothing read", g)
			}
			got = append(got, g.Part)
		}
		want := slices.DeleteFunc(Parts(), func(p string) bool { return p == PartExposure && !asked })
		if !slices.Equal(got, want) {
			t.Errorf("exposure asked for: %t; failed names %q, want %q", asked, got, want)
		}
	}
}

func TestInputIsLimited(t *testing.T) {
	names := func(n int) []string { return slices.Repeat([]string{"telnetd"}, n) }
	for _, c := range []struct {
		what string
		in   Input
		ok   bool
	}{
		{"128 packages", Input{Packages: names(MaxPackages)}, true},
		{"129 packages", Input{Packages: names(MaxPackages + 1)}, false},
		{"64 keys", Input{Sysctls: names(MaxSysctls)}, true},
		{"65 keys", Input{Sysctls: names(MaxSysctls + 1)}, false},
	} {
		raw, err := json.Marshal(c.in)
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.NewValidator().ValidateInput(Action(), raw); (err == nil) != c.ok {
			t.Errorf("%s: %v, want accepted: %t", c.what, err, c.ok)
		}
	}
}
