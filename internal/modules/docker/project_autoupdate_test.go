package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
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
	if _, err := k.prepareCompose(ctx, h.env(""), ComposeInput{Project: "blog"}, true); strings.Contains(errcode.From(err).Detail, "not known") {
		t.Errorf("prepare a Compose run: %v", err)
	}
	if _, err := k.prepareCompose(ctx, h.env(""), ComposeInput{Project: "ghost"}, true); !strings.Contains(errcode.From(err).Detail, "not known") {
		t.Errorf("prepare a Compose run of no project: %v, want it refused as not known", err)
	}
}

// Whoever sets a window is told now which containers outside the project an update
// leaves without a network: nobody reads the plan of an automatic one.
func TestPlanOfAWindowNamesNetworkUsersOutside(t *testing.T) {
	ctx := context.Background()
	h := newDKHost(t)
	ccDiscover(t, h, "shop", "/srv/shop", []string{"/srv/shop/compose.yaml"}, nil)
	ccDiscover(t, h, "blog", "/var/lib/darkpanel-data/stacks/blog/repo", []string{"/var/lib/darkpanel-data/stacks/blog/repo/compose.yaml"}, nil)
	plan := func(project, start string, want ...string) {
		t.Helper()
		in, _ := json.Marshal(ProjectAutoUpdateInput{Project: project, Start: start, End: map[bool]string{true: "04:00"}[start != ""]})
		out, err := h.dk().projectAutoUpdate().Handler.Plan(ctx, h.env(""), in)
		if err != nil || !slices.Equal(nuLines(out), want) {
			t.Errorf("the plan for %s says %q (%v), want %q", project, nuLines(out), err, want)
		}
	}
	plan("shop", "02:00")
	for _, p := range []string{"shop", "blog"} {
		h.docker.put(dkContainer(p+"-vpn-1", dkRunning, dkLabels(map[string]string{projectLabelName: p, serviceLabel: "vpn"})))
		h.docker.put(dkContainer(p+"-app-1", dkRunning, dkLabels(map[string]string{projectLabelName: p, serviceLabel: "app"}), nuUses(p+"-vpn-1")))
		h.docker.put(dkContainer(p+"-by-id", dkRunning, nuUses(p+"-vpn-1")))
		h.docker.put(dkContainer(p+"-by-name", dkRunning, func(c *dockerapi.ContainerJSON) { c.HostConfig.NetworkMode = "container:" + p + "-vpn-1" }))
	}
	const byID = "-container %[1]s-by-id uses the network of container %[1]s-vpn-1: once that one is recreated, it has none and does not start again until it is made anew too"
	const byName = "container %[1]s-by-name uses the network of container %[1]s-vpn-1, and "
	plan("shop", "02:00", fmt.Sprintf(byID, "shop"), fmt.Sprintf("+"+byName, "shop")+"is restarted after it")
	plan("blog", "02:00", fmt.Sprintf(byID, "blog"), fmt.Sprintf("-"+byName, "blog")+"has none from then on until you restart it")

	if err := autoupdate.SetWindow(ctx, h.db, "shop", autoupdate.Window{Start: "02:00", End: "04:00"}); err != nil {
		t.Fatal(err)
	}
	plan("shop", "")

	h.docker.fail("ListContainers", dockerapi.ErrUnavailable)
	out, err := h.dk().projectAutoUpdate().Handler.Plan(ctx, h.env(""), json.RawMessage(`{"project":"shop","start":"03:00","end":"05:00"}`))
	if err != nil || !strings.Contains(fmt.Sprint(out.Diff), "Docker did not say which containers outside the project") {
		t.Errorf("the plan without Docker says %v (%v)", out.Diff, err)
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
