package derp

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/derp/server"
	"github.com/darkraise/darkpanel/schemas"
)

// TestHeadscaleUsesRelay: a DERP server that a Headscale server lists as a relay is not removed, and the plan of a new
// certificate names that server.
func TestHeadscaleUsesRelay(t *testing.T) {
	h := newDPHost(t)
	cmServe(h, ServerStatus{Installed: true, Mode: server.ModeIP, HostName: "203.0.113.9"}, `{}`)
	cmSeed(t, h, 0)
	sql := func(query string, args ...any) {
		t.Helper()
		if _, err := h.ctlDB.Writer().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const at = "2026-12-23T12:00:00Z"
	for _, host := range []string{"h1", "h2"} {
		sql(`INSERT INTO core_hosts (id, name, state, created_at) VALUES (?, ?, 'enrolled', ?)`, host, "web-"+host[1:], at)
	}
	sql(`INSERT INTO headscale_servers (host_id, domain, relays, checked_at) VALUES ('h1', 'hs.example.com', '[{"hostId":"`+cmHost+`"}]', ?),
		('h2', 'hs2.example.com', '[{"hostId":"h9"}]', ?)`, at, at)

	_, err := cmSteps(t, h.dp(), h)
	const want = "hs.example.com on web-1 uses this relay; take it out of its list first, or remove web-1 from the fleet if it no longer exists"
	if e := errcode.From(err); e.Code != errcode.HeadscaleInUse || e.Detail != want {
		t.Errorf("the removal of a relay in use: %v\nwant %s: %s", err, errcode.HeadscaleInUse, want)
	}
	steps, err := cgSteps(t, h, h.dp().certRotate(), CertRotateInput{HostID: cmHost})
	if err != nil || len(steps) != 1 || string(steps[0].Input) != `{"usedBy":["hs.example.com"]}` {
		t.Fatalf("the rotation has the steps %+v, %v", steps, err)
	}
	relay := crInstalled(t)
	out, err := relay.dp().certRenew().Handler.Plan(t.Context(), relay.env(""), steps[0].Input)
	line := core.DiffLine{Op: " ", Text: "devices of hs.example.com refuse this relay until its relay list is updated"}
	if err != nil || !slices.Contains(out.Diff, line) {
		t.Errorf("the plan of the certificate is %+v, %v; want %q", out.Diff, err, line.Text)
	}

	// The controller refuses a step whose input has a field that the schema of the host's agent lacks.
	h.agent(cmHost).Older = true
	steps, err = cgSteps(t, h, h.dp().certRotate(), CertRotateInput{HostID: cmHost})
	if err != nil || len(steps) != 1 {
		t.Fatalf("with an older agent the rotation has the steps %+v, %v", steps, err)
	}
	raw, err := schemas.FS.ReadFile("released/v1.0.0-beta.1/derp.cert.renew/v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var released struct{ Input any }
	if err := json.Unmarshal(raw, &released); err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("urn:older", released.Input); err != nil {
		t.Fatal(err)
	}
	knows, err := c.Compile("urn:older")
	if err != nil {
		t.Fatal(err)
	}
	if input, err := jsonschema.UnmarshalJSON(bytes.NewReader(steps[0].Input)); err != nil || knows.Validate(input) != nil {
		t.Errorf("an older agent does not know the input %s: %v", steps[0].Input, errors.Join(err, knows.Validate(input)))
	}
	h.agent(cmHost).Older = false

	sql(`UPDATE headscale_servers SET relays = '[]'`)
	if _, err := cmSteps(t, h.dp(), h); err != nil {
		t.Errorf("the removal of a relay that nobody lists: %v", err)
	}
	if steps, err := cgSteps(t, h, h.dp().certRotate(), CertRotateInput{HostID: cmHost}); err != nil || string(steps[0].Input) != `{}` {
		t.Errorf("the rotation then has the steps %+v, %v", steps, err)
	}
}
