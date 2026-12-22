package panel

import (
	"context"
	"reflect"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

// TestNamesInUse: the panel uses the name of its live exposure, and none before one or once it is gone.
func TestNamesInUse(t *testing.T) {
	ctx := context.Background()
	db := fdDB(t)
	inUse := func() []core.UsedName {
		t.Helper()
		got, err := Module().(core.NameUser).NamesInUse(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := inUse(); len(got) != 0 {
		t.Errorf("names without an exposure = %+v, want none", got)
	}
	gone := fdRow("c1")
	gone.Hostname, gone.State, gone.RemovalChangeID = "old.example.org", StateRevoked, "r1"
	fdInsertChange(t, db, "r1", ActionRemove, "completed")
	fdInsertExposure(t, db, gone)
	if got := inUse(); len(got) != 0 {
		t.Errorf("names with an exposure that is gone = %+v, want none", got)
	}
	fdInsertExposure(t, db, fdRow("c2"))
	want := []core.UsedName{{Name: "panel.example.org", User: "the panel", Page: "/hosts/h1/panel", PageTitle: "Panel exposure",
		Advice: core.AdviceNewAddress}}
	if got := inUse(); !reflect.DeepEqual(got, want) {
		t.Errorf("names with a live exposure = %+v, want %+v", got, want)
	}
}
