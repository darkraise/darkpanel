package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
)

func TestRegistryLogout(t *testing.T) {
	r := newRegistryRig(t)
	ctx := context.Background()
	r.signIn("ghcr.io", "acme", "first")
	r.signIn("ghcr.io", "acme-bot", "second")
	r.signIn("docker.io", "acme-hub", "third")
	for i := range 12 {
		icContainer(r.h, fmt.Sprintf("app-%02d", i), "ghcr.io/acme/app:1", nil)
	}
	icContainer(r.h, "web-1", "nginx:1.27", nil)
	icContainer(r.h, "zz-billing-1", "acme/billing:2", nil)
	icContainer(r.h, "tools-1", "quay.io/acme/tools:1", nil)
	// The host built these itself, which the last check of the images found.
	for i := range 11 {
		icContainer(r.h, fmt.Sprintf("shop-%02d", i), "shop-worker:dev", nil)
	}
	for ref, status := range map[string]string{"shop-worker:dev": "local", "acme/billing:2": "unknown"} {
		if _, err := r.h.db.Writer().ExecContext(ctx, "INSERT INTO docker_image_checks (ref, status, checked_at) VALUES (?, ?, ?)", ref, status, checkTime(r.h.clock.Now())); err != nil {
			t.Fatal(err)
		}
	}
	in := RegistryLogoutInput{Registry: "https://ghcr.io/"}
	pv, err := r.plan("logout", in)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := diffText(pv.Diff), "- the sign-in of acme-bot to ghcr.io\n"+
		"  containers made from images of ghcr.io: app-00, app-01, app-02, app-03, app-04, app-05, app-06, app-07, app-08, app-09 and 2 more\n"+
		"  running containers keep running; private images of ghcr.io can then not be pulled, checked or updated\n"+
		"  older copies of the agent's database keep the sealed password: revoke the token at ghcr.io to end its use\n"; got != want || pv.Confirmation != "ghcr.io" {
		t.Errorf("the plan asks for %q and says\n%swant ghcr.io and\n%s", pv.Confirmation, got, want)
	}
	if _, err := r.eng.Apply(ctx, registryAdmin, pv.PlanID, core.ApplyOptions{Confirmation: "yes"}); errcode.From(err).Code != errcode.PlanConfirmationNeeded || r.stored("ghcr.io") == nil {
		t.Errorf("an apply without the registry's name = %v, want %s", err, errcode.PlanConfirmationNeeded)
	}
	v, err := r.eng.Apply(ctx, registryAdmin, pv.PlanID, core.ApplyOptions{Confirmation: "ghcr.io"})
	if err != nil || v.State != core.StateCompleted || string(v.Output) != `{"registry":"ghcr.io","user":"acme-bot"}` {
		t.Fatalf("the sign-out ended %s with %s: %+v, %v", v.State, v.Output, v.Error, err)
	}
	if got, want := string(r.h.files[registryFile].Data), `{"auths":{"https://index.docker.io/v1/":{"auth":"YWNtZS1odWI6dGhpcmQ="}}}`+"\n"; got != want || r.stored("ghcr.io") != nil {
		t.Errorf("the row is %+v and the file holds %s, want no row and %s", r.stored("ghcr.io"), got, want)
	}

	// The password that the second sign-in replaced goes with the next purge.
	if err := r.eng.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	if n := r.count("SELECT count(*) FROM core_effects WHERE secret_ct IS NOT NULL"); n != 0 {
		t.Errorf("%d effects keep a password, want none", n)
	}
	for registry, want := range map[string]string{"ghcr.io": "this host has no sign-in to ghcr.io", "r.example": "this host has no sign-in to r.example"} {
		_, err := r.plan("logout", RegistryLogoutInput{Registry: registry})
		if e := errcode.From(err); e.Code != errcode.NotFound || e.Detail != want || !core.IsDefinite(err) {
			t.Errorf("a sign-out of %s = %v, want %s %q", registry, err, errcode.NotFound, want)
		}
	}
	_, err = r.plan("logout", RegistryLogoutInput{Registry: "ghcr.io/acme"})
	wantProblem(t, "a sign-out of a path", err, errcode.InvalidInput, "/registry", "name the registry without a path, such as ghcr.io")

	// The last one takes the file along.
	if pv, err = r.plan("logout", RegistryLogoutInput{Registry: "docker.io"}); err != nil {
		t.Fatal(err)
	}
	if got, want := diffText(pv.Diff), "- the sign-in of acme-hub to Docker Hub\n"+
		"  containers made from images of Docker Hub: web-1, zz-billing-1\n"+
		"  running containers keep running; private images of Docker Hub can then not be pulled, checked or updated\n"+
		"  older copies of the agent's database keep the sealed password: revoke the token at Docker Hub to end its use\n"+
		"  public images are pulled without an account again, under the limit for this host's address\n"; got != want || pv.Confirmation != "docker.io" {
		t.Errorf("the plan asks for %q and says\n%swant docker.io and\n%s", pv.Confirmation, got, want)
	}
	if v := r.change("logout", RegistryLogoutInput{Registry: "docker.io"}); v.State != core.StateCompleted {
		t.Errorf("the last sign-out ended %s: %+v", v.State, v.Error)
	}
	if f, ok := r.h.files[registryFile]; ok || r.count("SELECT count(*) FROM docker_registry_logins") != 0 {
		t.Errorf("the last sign-out left the file %s", f.Data)
	}
}

// The password that a sign-in replaced is kept for the undo of that change, which
// needs the sign-in to be there. It goes with the sign-in, whoever removes that
// and however the change that did it ends.
func TestRegistryRemovalErasesFormer(t *testing.T) {
	for name, c := range map[string]struct {
		remove func(r *registryRig)
		kept   int // the replaced passwords of ghcr.io and quay.io that are left
	}{
		"Docker's uninstall": {func(r *registryRig) {
			if err := r.signIns().RemoveAll(context.Background()); err != nil {
				r.t.Fatal(err)
			}
		}, 0},
		"a sign-out that fails afterwards": {func(r *registryRig) {
			readFile := r.k.d.readFile
			r.k.d.readFile = func(name string) ([]byte, error) {
				if r.stored("ghcr.io") == nil {
					return nil, errDKBoom
				}
				return readFile(name)
			}
			r.eng.Close()
			r.start()
			if v := r.change("logout", RegistryLogoutInput{Registry: "ghcr.io"}); v.State != core.StateFailed {
				r.t.Errorf("the sign-out ended %s", v.State)
			}
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegistryRig(t)
			for _, registry := range []string{"ghcr.io", "quay.io"} {
				r.signIn(registry, "acme", "first")
				r.signIn(registry, "acme", "second")
			}
			kept := func() int {
				t.Helper()
				if err := r.eng.Purge(context.Background()); err != nil {
					t.Fatal(err)
				}
				return r.count("SELECT count(*) FROM core_effects WHERE secret_ct IS NOT NULL")
			}
			if n := kept(); n != 2 {
				t.Fatalf("%d replaced passwords are kept, want both", n)
			}
			c.remove(r)
			if n := kept(); r.stored("ghcr.io") != nil || n != c.kept {
				t.Errorf("the row is %+v and %d replaced passwords are left, want no row and %d", r.stored("ghcr.io"), n, c.kept)
			}
		})
	}
}

// failingRemovals are the host's files, none of which can be written or deleted.
type failingRemovals struct{ *dkHost }

func (failingRemovals) WriteManaged(context.Context, string, string, string, []byte, fs.FileMode, int, int) error {
	return errDKBoom
}

func (failingRemovals) RemoveManaged(context.Context, string, string, string) error { return errDKBoom }

func TestRegistryLogoutFails(t *testing.T) {
	r := newRegistryRig(t)
	ctx := context.Background()
	r.signIn("ghcr.io", "acme", "right")
	r.signIn("quay.io", "acme", "right")
	h, in := registryLogoutHandler{k: r.k}, RegistryLogoutInput{Registry: "ghcr.io"}
	file := string(r.h.files[registryFile].Data)

	env := r.h.env("")
	env.Files = failingRemovals{r.h}
	if _, err := h.Apply(ctx, env, in); errcode.From(err).Code != errcode.DockerComposeUnavailable || !errors.Is(err, errDKBoom) {
		t.Errorf("a sign-out whose file can be neither written nor deleted = %v, want %s", err, errcode.DockerComposeUnavailable)
	}
	if r.stored("ghcr.io") == nil || string(r.h.files[registryFile].Data) != file {
		t.Errorf("it left the row %+v and the file %s, want both as they were", r.stored("ghcr.io"), r.h.files[registryFile].Data)
	}
	if err := h.Verify(ctx, env, in, RegistryLogout{}); err == nil {
		t.Error("Verify passes with the row still there")
	}
	if v := r.change("logout", in); v.State != core.StateCompleted {
		t.Fatalf("the sign-out ended %s: %+v", v.State, v.Error)
	}
	r.change("logout", RegistryLogoutInput{Registry: "quay.io"})
	r.h.files[registryFile] = dkFile{Mode: 0o600, Data: []byte(file)}
	if err := h.Verify(ctx, env, in, RegistryLogout{}); err == nil {
		t.Error("Verify passes with the entry still in the file")
	}

	// A container that the Engine cannot show keeps nobody from signing out.
	r.signIn("ghcr.io", "acme", "right")
	icContainer(r.h, "broken-1", "sha256:"+dkID("broken"), nil)
	icContainer(r.h, "web-1", "ghcr.io/acme/web:1", nil)
	r.h.docker.fail("InspectContainer", dkAPIError(500, "layer does not exist"))
	if pv, err := r.plan("logout", in); err != nil || !strings.Contains(diffText(pv.Diff), "images of ghcr.io: web-1\n") {
		t.Errorf("the plan beside a broken container = %v:\n%s", err, diffText(pv.Diff))
	}
	if got := r.h.docker.calls(); got[len(got)-1] != "InspectContainer" {
		t.Errorf("the broken container was not looked at: %q", got)
	}
}

func TestRegistryList(t *testing.T) {
	r := newRegistryRig(t)
	ctx := context.Background()
	list := func() json.RawMessage {
		t.Helper()
		raw, err := r.eng.Read(ctx, registryAdmin, core.ActionRef{Name: "docker.registry.list", Version: 1}, json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	rdSame(t, list(), `{"registries":[]}`)
	at := r.h.clock.Now()
	for _, l := range []registryauth.Login{
		{Registry: "r.example:5000", Username: "d", State: registryauth.Accepted},
		{Registry: "quay.io", Username: "c", State: registryauth.Refused, StateAt: at.Add(time.Minute)},
		{Registry: "ghcr.io", Username: "a", State: registryauth.Accepted},
		{Registry: "harbor.example.com", Username: "b", State: registryauth.Unchecked},
	} {
		l.Password, l.Tag, l.SetAt = "s3cret", "t", at
		if l.StateAt.IsZero() {
			l.StateAt = at
		}
		if err := r.signIns().Put(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.h.db.Writer().ExecContext(ctx, "UPDATE docker_registry_logins SET password_ct = x'00' WHERE registry = 'r.example:5000'"); err != nil {
		t.Fatal(err)
	}
	const set = `"setAt":"2026-10-30T12:00:00.000000000Z"`
	rdSame(t, list(), `{"registries":[`+strings.Join([]string{
		`{"registry":"ghcr.io","user":"a",` + set + `,"state":"accepted","stateAt":"2026-10-30T12:00:00.000000000Z"}`,
		`{"registry":"harbor.example.com","user":"b",` + set + `,"state":"unchecked","stateAt":"2026-10-30T12:00:00.000000000Z"}`,
		`{"registry":"quay.io","user":"c",` + set + `,"state":"refused","stateAt":"2026-10-30T12:01:00.000000000Z"}`,
		`{"registry":"r.example:5000","user":"d",` + set + `,"state":"unreadable","stateAt":"2026-10-30T12:00:00.000000000Z"}`,
	}, ",")+`]}`)
	if n := len(r.h.docker.asked); n != 0 {
		t.Errorf("the list asked %d registries", n)
	}
}
