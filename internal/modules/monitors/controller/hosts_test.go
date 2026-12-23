package controller_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
)

func TestHostGoes(t *testing.T) {
	inFleet(t, func(f *fleet) {
		api, shop, wiki := f.at("api", "web-2", "ctl"), f.at("shop", "", "web-2"), f.at("wiki", "", "web-2")
		f.pass(time.Minute)
		eng := f.start(coreactions.Module(coreactions.Deps{}))
		plan := func(name string, want ...string) core.PlanView {
			t.Helper()
			p, err := eng.Plan(f.Context(), admin, core.ActionRef{Name: name, Version: 1}, json.RawMessage(`{"hostId":"web-2"}`), core.PlanOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, l := range lines(p) {
				if strings.Contains(l, "monitor") {
					got = append(got, l)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("the plan of %s says %q, want %q", name, got, want)
			}
			return p
		}
		rename := func(id, name string) {
			d := f.details(admin, id).Definition
			d.Name = name
			f.run("monitor.update", controller.UpdateInput{ID: id, Definition: d})
		}
		apply := func(p core.PlanView) error {
			_, err := eng.Apply(f.Context(), admin, p.PlanID, core.ApplyOptions{Confirmation: "web-2"})
			return err
		}

		p := plan("core.host.revoke", "  monitors shop and wiki are checked from it and are not measured until it is enrolled again or another host is chosen")
		rename(wiki, "blog")
		if err := apply(p); err != nil {
			t.Errorf("a revocation after an edit: %v", err)
		}
		f.fail("web-2", offline)
		const checked = "  monitors blog and shop are checked from it and are not measured until another host is chosen"
		p = plan("core.host.delete", "  monitor api stays and belongs to no host", checked)
		rename(api, "store")
		if err := apply(p); errcode.From(err).Code != errcode.PlanStateChanged {
			t.Errorf("a deletion after an edit answers %v", err)
		}
		if err := apply(plan("core.host.delete", "  monitor store stays and belongs to no host", checked)); err != nil {
			t.Fatal(err)
		}
		f.pass(5 * time.Minute)
		if m := f.details(admin, api).Monitor; len(f.list(admin).Monitors) != 3 || m.HostID != "" || m.State != "up" {
			t.Errorf("after the deletion there are %d monitors, and the one that belonged to the host is %s", len(f.list(admin).Monitors), short(m))
		}
		for _, id := range []string{shop, wiki} {
			if s := f.state(id); !strings.HasPrefix(s, "unmeasured since ") || !strings.HasSuffix(s, ": the host it was checked from was deleted") {
				t.Errorf("a monitor that it checked is %s", s)
			}
		}
	})
}
