package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func TestChangeOutputRoute(t *testing.T) {
	h := newHarnessWith(t)
	var takes []string
	taken := map[string]bool{}
	h.disp.ChangeFunc = func(_ context.Context, p core.Principal, id string) (core.ChangeView, error) {
		if id == "missing" {
			return core.ChangeView{}, errcode.New(errcode.ChangeNotFound, "no change")
		}
		return core.ChangeView{ID: id, Action: "demo.item.add", Version: 1, Class: core.ClassComposite,
			State: core.StateCompleted, Actor: p.Actor, CreatedAt: changeTime, UpdatedAt: changeTime}, nil
	}
	h.disp.TakeOutputFunc = func(_ context.Context, p core.Principal, ch core.ChangeRef) (json.RawMessage, error) {
		id := ch.ID
		if v, _ := h.disp.ChangeFunc(context.Background(), p, id); ch != v.Ref() {
			t.Errorf("the take names %+v, and its caller was authorized for %+v", ch, v.Ref())
		}
		takes = append(takes, strings.SplitN(p.Actor, ":", 2)[0]+" "+id)
		if taken[id] {
			return nil, errcode.New(errcode.ChangeNotFound, "no output")
		}
		taken[id] = true
		return json.RawMessage(`{"password":"s3cret"}`), nil
	}
	session, csrf := h.login()
	tok := h.token(core.ScopeAdmin)
	for _, c := range []struct {
		name string
		req  *http.Request
	}{
		{"session", withSession(request("POST", "/api/v1/changes/c1/output", ""), session, csrf)},
		{"token", withToken(request("POST", "/api/v1/changes/c2/output", ""), tok)},
	} {
		rec := h.serve(c.req)
		if rec.Code != http.StatusOK || rec.Body.String() != `{"value":{"password":"s3cret"}}` || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %s, Cache-Control %q", c.name, rec.Code, rec.Body, rec.Header().Get("Cache-Control"))
		}
	}
	wantProblem(t, "a second take", h.serve(withToken(request("POST", "/api/v1/changes/c2/output", ""), tok)),
		http.StatusNotFound, errcode.ChangeNotFound)
	wantProblem(t, "an unknown change", h.serve(withToken(request("POST", "/api/v1/changes/missing/output", ""), tok)),
		http.StatusNotFound, errcode.ChangeNotFound)
	wantProblem(t, "a read token", h.serve(withToken(request("POST", "/api/v1/changes/c3/output", ""), h.token(core.ScopeRead))),
		http.StatusForbidden, errcode.Forbidden)
	if want := []string{"user c1", "token c2", "token c2"}; !slices.Equal(takes, want) {
		t.Errorf("takes %q, want %q", takes, want)
	}
}
