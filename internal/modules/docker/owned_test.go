package docker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// TestEFOwner: the owner is the darkpanel.module label, and an owned object
// is refused with docker.owned naming the kind, the object and the module;
// the refusal committed nothing, so it is Definite.
func TestEFOwner(t *testing.T) {
	owned := map[string]string{core.LabelModule: "npm", "other": "x"}
	if got := ownerOf(owned); got != "npm" {
		t.Errorf("ownerOf = %q, want npm", got)
	}
	for _, labels := range []map[string]string{nil, {}, {"other": "x"}, {core.LabelModule: ""}} {
		if got := ownerOf(labels); got != "" {
			t.Errorf("ownerOf(%v) = %q, want empty", labels, got)
		}
		if err := refuseOwned("network", "web", labels); err != nil {
			t.Errorf("refuseOwned(%v) = %v, want nil", labels, err)
		}
	}
	err := refuseOwned("network", "web", owned)
	var coded *errcode.Error
	if !errors.As(err, &coded) || coded.Code != errcode.DockerOwned || coded.Detail != "network web belongs to module npm" {
		t.Fatalf("refuseOwned = %#v, want docker.owned %q", err, "network web belongs to module npm")
	}
	if !core.IsDefinite(err) {
		t.Error("the refusal is not Definite")
	}
}

// TestStacksTreeOwned: a project recorded with its working directory in the
// stacks tree belongs to the stacks module, so no docker Compose action
// runs on it, while the projects read still lists it.
func TestStacksTreeOwned(t *testing.T) {
	h := newDKHost(t)
	dir := "/var/lib/darkpanel-data/stacks/shop/repo"
	ccDiscover(t, h, "shop", dir, []string{dir + "/compose.yaml"}, nil)
	k := h.dk()
	for _, def := range []core.ActionDef{k.composeUp(), k.composeDown(), k.composePull(), k.composeRestart()} {
		_, err := def.Handler.Plan(context.Background(), h.env(""), json.RawMessage(`{"project":"shop"}`))
		ccRefused(t, err, errcode.DockerOwned, "project shop belongs to module stacks")
	}
	if len(h.cmds) != 0 {
		t.Errorf("ran %d commands for a stacks project, want none", len(h.cmds))
	}
	h.files[dir+"/compose.yaml"] = dkFile{Mode: 0o644}
	list, err := k.projects(context.Background(), h.env(""))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(list.Projects, func(p Project) bool { return p.Name == "shop" }) {
		t.Errorf("projects %+v, want shop listed", list.Projects)
	}
}
