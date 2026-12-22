package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/schema"
)

// svoModule has a read that only a controller service dispatches, and a
// plain one beside it.
type svoModule struct{}

func (svoModule) Manifest() core.Manifest {
	h := demoHandler[demoInput, demoOutput]{}
	return core.Manifest{ID: "svo", Version: 1, Actions: []core.ActionDef{
		core.DefineRead(core.ActionSpec{Name: "svo.check.run", Version: 1, Side: core.SideAgent, ServiceOnly: true}, h),
		core.DefineRead(core.ActionSpec{Name: "svo.check.list", Version: 1, Side: core.SideAgent}, h),
	}}
}

func TestServiceOnly(t *testing.T) {
	h := newHarnessWith(t, svoModule{})
	var read []string
	h.disp.ReadFunc = func(_ context.Context, _ core.Principal, _ string, a core.ActionRef, _ json.RawMessage) (json.RawMessage, error) {
		read = append(read, a.Name)
		return json.RawMessage(`{}`), nil
	}
	admin := h.token(core.ScopeAdmin)
	for _, op := range []string{opRead, opPlan, opApply, opReveal} {
		body := `{"input":{"name":"x"}}`
		if op == opApply {
			body = `{"planId":"p1"}`
		}
		path := "/api/v1/hosts/h1/actions/svo.check.run/v1/" + op
		decodeProblem(t, h.serve(withToken(request("POST", path, body), admin)), 404, errcode.ActionUnknown)
	}
	path := "/api/v1/hosts/h1/actions/svo.check.list/v1/read"
	if rec := h.serve(withToken(request("POST", path, `{"input":{"name":"x"}}`), admin)); rec.Code != 200 {
		t.Errorf("the plain read answered %d %s", rec.Code, rec.Body)
	}
	if !slices.Equal(read, []string{"svo.check.list"}) {
		t.Errorf("the dispatcher read %q, want the plain read only", read)
	}

	avrServe(t, h, func(context.Context, string, string) (core.ModuleAvailability, error) {
		return core.ModuleAvailability{Module: "svo", Available: true, Actions: []core.ActionAvailability{
			{Name: "svo.check.run", Available: true}, {Name: "svo.check.list", Available: true}}}, nil
	})
	rec := h.serve(withToken(request("GET", "/api/v1/hosts/h1/modules/svo/availability", ""), admin))
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "svo.check.run") || !strings.Contains(rec.Body.String(), "svo.check.list") {
		t.Errorf("availability answered %d %s, want the plain read only", rec.Code, rec.Body)
	}

	reg, err := core.NewRegistry(svoModule{})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckOpenAPI(reg); err != nil {
		t.Errorf("CheckOpenAPI: %v", err)
	}
	doc, err := schema.OpenAPI(reg, Routes())
	if err != nil {
		t.Fatal(err)
	}
	listed := strings.Replace(string(doc), "svo.check.list/v1/read", "svo.check.run/v1/read", 1)
	err = checkOpenAPI(reg, (&Server{}).networkRoutes(), []byte(listed))
	if err == nil || !strings.Contains(err.Error(), "service-only action svo.check.run is listed") {
		t.Errorf("a document that lists the action: %v, want it found", err)
	}
}
