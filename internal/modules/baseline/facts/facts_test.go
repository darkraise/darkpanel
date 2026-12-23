package facts

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/schema"
)

// The controller tells a part an agent does not know by its absent key, and
// reads the reason of a missing one from failed by the same name.
func TestPartsAreTheKeysOfFacts(t *testing.T) {
	raw, err := json.Marshal(answerOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"failed", "cut"} {
		if string(keys[key]) != "[]" {
			t.Errorf("%s is %s, want an empty list", key, keys[key])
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
	if r := newReader(newHost(t).deps()); len(r.parts) != len(Parts()) {
		t.Errorf("%d parts have a reader, want %d", len(r.parts), len(Parts()))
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
