package docker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
)

// A project has no record until its containers were listed once. Nobody may have
// done that since it was started.
func TestProjectStartedAMomentAgoIsKnown(t *testing.T) {
	ctx := context.Background()
	h, k := icHost(t)
	icImage(h, "nginx:1.27", icDigest('d'), icDigest('d'))
	icContainer(h, "shop-web-1", "nginx:1.27", icLabels("shop"))
	in := json.RawMessage(`{"project":"shop","start":"23:30","end":"01:00"}`)
	if _, err := k.projectAutoUpdate().Handler.Plan(ctx, h.env(""), in); err != nil {
		t.Errorf("plan the update window: %v", err)
	}
	if _, ok, err := loadProject(ctx, h.db, "shop"); err != nil || !ok {
		t.Errorf("the project is not recorded (%v)", err)
	}

	icContainer(h, "blog-web-1", "nginx:1.27", icLabels("blog"))
	if _, err := k.prepareCompose(ctx, h.env(""), ComposeInput{Project: "blog"}); strings.Contains(errcode.From(err).Detail, "not known") {
		t.Errorf("prepare a Compose run: %v", err)
	}
	if _, err := k.prepareCompose(ctx, h.env(""), ComposeInput{Project: "ghost"}); !strings.Contains(errcode.From(err).Detail, "not known") {
		t.Errorf("prepare a Compose run of no project: %v, want it refused as not known", err)
	}
}

func TestProjectAutoUpdateSetting(t *testing.T) {
	ctx := context.Background()
	h := newDKHost(t)
	ccDiscover(t, h, "shop", "/srv/shop", []string{"/srv/shop/compose.yaml"}, nil)
	ccDiscover(t, h, "blog", "/var/lib/darkpanel-data/stacks/blog/repo", []string{"/var/lib/darkpanel-data/stacks/blog/repo/compose.yaml"}, nil)
	ccDiscover(t, h, "darkpanel-db-pg1", "/var/lib/darkpanel-data/databases/pg1", []string{"/var/lib/darkpanel-data/databases/pg1/compose.yaml"}, nil)
	ccDiscover(t, h, "darkpanel-tools", "/srv/darkpanel-tools", []string{"/srv/darkpanel-tools/compose.yaml"}, nil)
	def := h.dk().projectAutoUpdate()

	for in, code := range map[string]errcode.Code{
		`{"project":"shop","start":"02:00","end":"02:59"}`:             errcode.InvalidInput,
		`{"project":"shop","start":"02:00"}`:                           errcode.InvalidInput,
		`{"project":"ghost","start":"02:00","end":"04:00"}`:            errcode.NotFound,
		`{"project":"darkpanel-db-pg1","start":"02:00","end":"04:00"}`: errcode.DockerOwned,
		`{"project":"darkpanel-tools","start":"02:00","end":"04:00"}`:  errcode.DockerOwned,
		`{"project":"shop"}`: errcode.InvalidInput, // already off
	} {
		if _, err := def.Handler.Plan(ctx, h.env(""), json.RawMessage(in)); rdCode(err) != code {
			t.Errorf("plan %s = %v, want %s", in, err, code)
		}
	}

	for _, p := range []string{"shop", "blog"} {
		in := json.RawMessage(`{"project":"` + p + `","start":"23:30","end":"01:00"}`)
		if _, err := def.Handler.Plan(ctx, h.env(""), in); err != nil {
			t.Fatalf("plan %s: %v", p, err)
		}
		if _, err := def.Handler.Apply(ctx, h.env("c-"+p), in); err != nil {
			t.Fatalf("apply %s: %v", p, err)
		}
		if w, _ := autoupdate.GetWindow(ctx, h.db, p); w != (autoupdate.Window{Start: "23:30", End: "01:00"}) {
			t.Errorf("%s's window = %v", p, w)
		}
	}
	effects := h.journal.effects()
	if len(effects) != 2 || effects[0].Resource != "docker.window:shop" {
		t.Fatalf("effects %+v, want one window effect per project", effects)
	}

	// A second change, then the undo of the first's successor restores 23:30-01:00.
	in := json.RawMessage(`{"project":"shop","start":"03:00","end":"05:00"}`)
	if _, err := def.Handler.Apply(ctx, h.env("c2"), in); err != nil {
		t.Fatal(err)
	}
	second := h.journal.effects()[2]
	if obs, err := def.Handler.Observe(ctx, h.env("c2"), second); err != nil || string(obs.Current.State) != `{"start":"03:00","end":"05:00"}` {
		t.Errorf("observe = %s, %v", obs.Current.State, err)
	}
	if _, err := def.Handler.Inverse(ctx, h.env("c2"), second); err != nil {
		t.Fatal(err)
	}
	if w, _ := autoupdate.GetWindow(ctx, h.db, "shop"); w != (autoupdate.Window{Start: "23:30", End: "01:00"}) {
		t.Errorf("after undo shop's window = %v, want 23:30-01:00", w)
	}
	if _, err := def.Handler.Inverse(ctx, h.env("c-shop"), effects[0]); err != nil {
		t.Fatal(err)
	}
	if w, _ := autoupdate.GetWindow(ctx, h.db, "shop"); !w.Off() {
		t.Errorf("after undoing the first change shop's window = %v, want off", w)
	}
}
