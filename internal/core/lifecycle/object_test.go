package lifecycle

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

func TestObjectOf(t *testing.T) {
	for input, want := range map[string]string{
		`{"project":"blog","profiles":["dev"]}`: "blog",
		`{"name":"","container":"web"}`:         "web",
		`{"names":["a","b","c","d","e"]}`:       "a, b, c and 2 more",
		`{"domains":[],"path":"/srv"}`:          "/srv",
		`{"id":7}`:                              "7",
		`{"secret":"[redacted]"}`:               "",
		`"[redacted]"`:                          "",
	} {
		if got := objectOf(json.RawMessage(input)); got != want {
			t.Errorf("objectOf(%s) = %q, want %q", input, got, want)
		}
	}
}

// The pages find what an entry is about by the same members as the CLI.
func TestObjectKeysAreThoseOfThePages(t *testing.T) {
	src, err := os.ReadFile("../../../web/src/lib/audited.ts")
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`(?m)^const OBJECT = \[(.*)\]$`).FindSubmatch(src)
	if list == nil {
		t.Fatal("audited.ts has no OBJECT list")
	}
	if got, want := `"`+strings.Join(objectKeys, `", "`)+`"`, string(list[1]); got != want {
		t.Errorf("objectKeys = %s\nOBJECT     = %s", got, want)
	}
}

func TestAChangeSaysWhatItIsAbout(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	for _, tc := range []struct{ named, want string }{{"the web server", "the web server"}, {"", "a"}} {
		f.host.object = tc.named
		pl := f.plan(alice, refAdd, `{"name":"a","value":"1"}`)
		v, err := f.eng.Apply(ctx, alice, pl.PlanID, core.ApplyOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if v.Object != tc.want {
			t.Errorf("a plan about %q made a change about %q, want %q", tc.named, v.Object, tc.want)
		}
		if read, err := f.eng.Change(ctx, v.ID); err != nil || read.Object != tc.want {
			t.Errorf("the change is read as about %q (%v), want %q", read.Object, err, tc.want)
		}
		entries, err := f.journal.Entries(ctx, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if last := entries[len(entries)-1]; last.ChangeID != v.ID || last.Object != tc.named {
			t.Errorf("the journal ends with change %s about %q, want %s about %q", last.ChangeID, last.Object, v.ID, tc.named)
		}
	}
}

// A failure that put itself back has nothing to undo, which the page and the
// notification of it say.
func TestAFailureSaysWhetherAnythingIsLeft(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	for input, want := range map[string]bool{`{"name":"a","value":"1","failApply":true}`: true, `{"name":"a","value":"1"}`: false} {
		v, err := f.eng.Apply(ctx, alice, f.plan(alice, refAdd, input).PlanID, core.ApplyOptions{})
		if err != nil {
			t.Fatal(err)
		}
		state := core.EffectSkipped
		if !want {
			state = core.EffectMade
		}
		if _, err := f.db.Writer().Exec(`INSERT INTO core_effects (change_id, seq, kind, resource, local, inverse_local, before_json, state,
			created_at, updated_at) VALUES (?, 7, 'modify', 'x', 1, 1, '{}', ?, '', '')`, v.ID, state); err != nil {
			t.Fatal(err)
		}
		if v, err = f.eng.Change(ctx, v.ID); err != nil || v.NothingLeft != want {
			t.Errorf("%s: the change says that nothing is left: %t (%v), want %t", input, v.NothingLeft, err, want)
		}
		entries, err := f.journal.Entries(ctx, 0, 0)
		if err != nil || entries[len(entries)-1].ChangeID != v.ID || entries[len(entries)-1].NothingLeft != want {
			t.Errorf("%s: the journal ends with %+v (%v), want nothing left %t", input, entries[len(entries)-1], err, want)
		}
	}
}
