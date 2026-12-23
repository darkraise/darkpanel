package databases

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
)

// Docker Hub limits what it gives to nobody in particular, so the images of the
// instances are pulled with the host's sign-in to it, whatever an agent that
// stopped left of its file, and with the docker module off too.
func TestRegistryCompose(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	im := r.keepImages()
	if _, err := r.db.Writer().Exec("INSERT INTO core_meta (key, value) VALUES ('module_enabled.docker', '0')"); err != nil {
		t.Fatal(err)
	}
	var found []string
	r.run.answer = func(verb string) *core.CmdResult {
		if verb == "up" || verb == "pull" {
			found = append(found, verb+" "+r.signIns.Entries()[registryauth.Key(registryauth.Hub)])
		}
		return nil
	}
	ran := func(what string, err error, want ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !slices.Equal(found, want) {
			t.Errorf("%s: Compose found %q, want %q", what, found, want)
		}
		found = nil
	}
	registryauthtest.SignIn(t, r.cfg.Base, registryauth.Hub, "one")
	if v := r.create(pg1); v.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", v.State, v.Error)
	}
	ran("a create", nil, "up one")

	im.mu.Lock()
	im.next[pgRef] = pgNext
	im.mu.Unlock()
	registryauthtest.SignIn(t, r.cfg.Base, registryauth.Hub, "two")
	j := &memEffects{}
	env := r.cfg.Base
	env.Effects, env.ChangeID = j, "c-update"
	h := updateHandler{m: r.m}
	_, err := h.Task(ctx, env, UpdateInput{Name: "pg1"})
	ran("an update", err, "pull two", "up two")
	registryauthtest.SignIn(t, r.cfg.Base, registryauth.Hub, "three")
	e := j.only(t)
	e.UndoTo = &e.Before
	_, err = h.Inverse(ctx, env, e)
	ran("its undo", err, "up three")
}

// An instance whose image the registry refuses is not there afterwards, and the
// error says what to do about the sign-in.
func TestRegistryRefusesTheImage(t *testing.T) {
	r := newRig(t)
	r.keepImages()
	registryauthtest.SignIn(t, r.cfg.Base, registryauth.Hub, "old")
	r.docker.Answer = registryauthtest.Refusal
	r.run.answer = func(verb string) *core.CmdResult {
		switch verb {
		case "config":
			return &core.CmdResult{Stdout: []byte(`{"services":{"db":{"image":"` + pgRef + `"}}}`)}
		case "up":
			return &core.CmdResult{ExitCode: 18, Stderr: registryauthtest.WrongPassword(pgRef)}
		}
		return nil
	}
	const want = "Docker Hub refused the image of service db in instance pg1: it no longer accepts the sign-in stored on this host; " +
		"an admin can replace it under Registries on the host's Docker tab, and Check now there asks Docker Hub again"
	v := r.create(pg1)
	if v.State != core.StateFailed || v.Error == nil || v.Error.Code != string(errcode.DockerRegistryRefused) || v.Error.Message != want {
		t.Errorf("the create ended %s: %+v, want %s: %s", v.State, v.Error, errcode.DockerRegistryRefused, want)
	}
	ups := 0
	for _, cmd := range r.run.vectors() {
		if strings.HasSuffix(cmd, "up -d --no-build") {
			ups++
		}
	}
	if ups != 2 {
		t.Errorf("Compose ran up %d times, want once more without the sign-in", ups)
	}
	if text, _ := r.treeFile("pg1/compose.yaml"); text != "" || len(r.instances()) != 0 {
		t.Errorf("the create left files (%q) or a record (%v)", text, r.instances())
	}
}
