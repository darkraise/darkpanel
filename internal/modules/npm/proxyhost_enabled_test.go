package npm

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

// TestEveryAnswerSaysWhetherAProxyHostIsOn: a proxy host can be turned off in NPM, which none of the actions changes.
func TestEveryAnswerSaysWhetherAProxyHostIsOn(t *testing.T) {
	ctx := context.Background()
	for _, on := range []bool{true, false} {
		h, host := puSeed(t, puInput())
		n := h.nm()
		if !on {
			h.npm.DisableProxyHost(host.ID)
		}
		list, err := listProxyHostReader{n: n}.Read(ctx, h.env(""), ProxyHostListInput{})
		if err != nil || len(list.Items) != 1 || list.Items[0].Enabled != on {
			t.Errorf("turned on %t, the list is %+v (%v)", on, list.Items, err)
		}
		update := puInput(func(in *ProxyHostInput) { in.ForwardPort = 9090 })
		for i, tc := range []struct {
			def core.ActionDef
			in  any
		}{
			{n.proxyhostUpdate(), ProxyHostUpdateInput{ID: host.ID, ProxyHostInput: update}},
			{n.proxyhostWebsockets(), ProxyHostWebsocketsInput{Domain: puDomain, Websockets: true}},
			{n.proxyhostWebsockets(), ProxyHostWebsocketsInput{Domain: puDomain, Websockets: true}}, // which it has already
			{n.proxyhostRemove(), ProxyHostRemoveInput{ID: host.ID}},
		} {
			change := string(rune('a' + i))
			h.addChange(change, tc.def.Spec.Name)
			out, err := tc.def.Handler.Apply(ctx, h.env(change), puJSON(t, tc.in))
			var view ProxyHostView
			if err != nil || json.Unmarshal(out, &view) != nil || view.ID != host.ID || view.Enabled != on {
				t.Errorf("turned on %t, %s answers %s (%v)", on, tc.def.Spec.Name, out, err)
			}
		}
	}

	h, n := paHost(t)
	if view, err := paApply(t, h, n, "c1", "", paInput("new.example.com")); err != nil || !view.Enabled {
		t.Errorf("a new proxy host is %+v (%v)", view, err)
	}
}
