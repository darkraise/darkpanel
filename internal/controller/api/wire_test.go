package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/auth"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// testLog returns a logger writing text lines into the returned buffer.
func testLog() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

// decodeProblem checks that rec holds a problem with status and code and
// returns it.
func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code errcode.Code) problem {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, status, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json", ct)
	}
	var p problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("problem is not JSON: %v; body %s", err, rec.Body)
	}
	if p.Code != code || p.Status != status || p.Type != "about:blank" || p.Title != code.Title() {
		t.Fatalf("problem = %+v, want code %s status %d", p, code, status)
	}
	return p
}

func TestWriteProblemStatuses(t *testing.T) {
	for code, status := range map[errcode.Code]int{
		errcode.InvalidJSON:             400,
		errcode.InvalidInput:            422,
		errcode.TooLarge:                413,
		errcode.UnsupportedMediaType:    415,
		errcode.MethodNotAllowed:        405,
		errcode.AuthRequired:            401,
		errcode.InvalidCredentials:      401,
		errcode.RateLimited:             429,
		errcode.CSRF:                    403,
		errcode.Forbidden:               403,
		errcode.NotFound:                404,
		errcode.ActionUnknown:           404,
		errcode.ModuleUnavailable:       409,
		errcode.PlanNotFound:            404,
		errcode.PlanExpired:             410,
		errcode.PlanStateChanged:        409,
		errcode.PlanPrincipalMismatch:   403,
		errcode.PlanConfirmationNeeded:  422,
		errcode.PlanGuardFailed:         409,
		errcode.ChangeNotFound:          404,
		errcode.ChangeNotPending:        409,
		errcode.LockHeld:                423,
		errcode.Unavailable:             503,
		errcode.DeadlineExceeded:        504,
		errcode.DockerEngineUnavailable: 503,
		errcode.BackupsNoSpace:          507,
		errcode.Internal:                500,
	} {
		log, _ := testLog()
		rec := httptest.NewRecorder()
		writeProblem(rec, log, errcode.New(code, "the detail"))
		p := decodeProblem(t, rec, status, code)
		want := "the detail"
		if code == errcode.Internal {
			want = code.Title()
		}
		if p.Detail != want {
			t.Errorf("%s: detail = %q, want %q", code, p.Detail, want)
		}
	}
}

func TestWriteProblemHidesInternalText(t *testing.T) {
	cause := errors.New("open /var/lib/darkpanel/controller.db: hunter2")
	for name, err := range map[string]error{
		"plain error":   cause,
		"wrapped":       errcode.Wrap(errcode.Internal, cause, "detail with hunter2"),
		"unknown code":  errcode.Wrap("made.up", cause, "hunter2"),
		"action code":   errcode.Wrap(errcode.ChangeRevertFailed, cause, ""),
		"with a field":  &errcode.Error{Code: errcode.Internal, Fields: []errcode.FieldError{{Path: "/x", Message: "hunter2"}}, Err: cause},
		"empty detail ": errcode.New(errcode.Internal, ""),
	} {
		log, logged := testLog()
		rec := httptest.NewRecorder()
		writeProblem(rec, log, err)
		if rec.Code != 500 {
			t.Fatalf("%s: status = %d, want 500", name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "hunter2") {
			t.Errorf("%s: body leaks the cause: %s", name, rec.Body)
		}
		var p problem
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		if p.Detail == "" || p.Errors != nil {
			t.Errorf("%s: problem = %+v, want a title detail and no errors", name, p)
		}
		if name != "empty detail " && !strings.Contains(logged.String(), "hunter2") {
			t.Errorf("%s: the cause was not logged: %s", name, logged)
		}
	}
}

// Who is no admin of the host reads the title in place of a program's words,
// and the log of the controller has them for nobody.
func TestProblemWordsForAdmins(t *testing.T) {
	h := accHarness(t)
	accExec(t, h, `INSERT INTO core_host_group_members (group_id, host_id) VALUES ('G', ?)`, accHostX)
	const words = `ERROR:  password "hunter2" is refused`
	refusal := errcode.Received(errcode.DatabasesEngineRefused, words, []errcode.FieldError{{Path: "/sql", Message: words}})
	h.disp.ResourceFunc = func(context.Context, core.Principal, string, string) (json.RawMessage, error) { return nil, refusal }
	h.disp.ReadFunc = func(context.Context, core.Principal, string, core.ActionRef, json.RawMessage) (json.RawMessage, error) {
		return nil, refusal
	}
	h.disp.PlanFunc = func(context.Context, core.Principal, string, core.ActionRef, json.RawMessage, core.PlanOptions) (core.PlanView, error) {
		return core.PlanView{}, refusal
	}
	h.disp.OpenStreamFunc = func(context.Context, core.Principal, string, string, string, url.Values) (io.ReadCloser, error) {
		return nil, refusal
	}
	h.disp.ApplyFunc = func(_ context.Context, _ core.Principal, hostID string, a core.ActionRef, _ string, _ core.ApplyOptions) (core.ChangeView, error) {
		return core.ChangeView{ID: "c1", HostID: hostID, Action: a.Name, Version: a.Version, State: core.StateFailed, Output: json.RawMessage(`{"once":1}`),
			Error: &core.ChangeError{Code: string(refusal.Code), Message: words}}, nil
	}
	h.disp.ChangeFunc = func(_ context.Context, _ core.Principal, id string) (core.ChangeView, error) {
		return core.ChangeView{ID: id, HostID: accHostG, Action: "demo.item.add", Version: 1, State: core.StateFailed}, nil
	}
	h.disp.StepsFunc = func(context.Context, core.Principal, core.ChangeRef) ([]core.StepView, error) {
		return []core.StepView{{ID: "s1", Host: accHostG, Action: core.ActionRef{Name: "demo.item.add", Version: 1},
			Error: &core.ChangeError{Code: string(errcode.ChildFailed), Message: "child c2 is failed: " + string(refusal.Code) + ": " + words}}}, nil
	}
	operate, admin := h.token(core.ScopeOperate), h.token(core.ScopeAdmin)
	host := "/api/v1/hosts/" + accHostG
	for _, tc := range []struct{ method, path, body string }{
		{"GET", host + "/resources/demo/status", ""},
		{"POST", host + "/actions/demo.item.get/v1/read", `{"input":{}}`},
		{"POST", host + "/actions/demo.item.add/v1/plan", `{"input":{}}`},
		{"POST", host + "/actions/demo.item.add/v1/apply", `{"planId":"p1"}`},
		{"GET", host + "/streams/sm/logs", ""},
		{"GET", "/api/v1/changes/c1/steps", ""},
	} {
		others := h.serve(withToken(request(tc.method, tc.path, tc.body), operate))
		if got := others.Body.String(); strings.Contains(got, "hunter2") || !strings.Contains(got, refusal.Code.Title()) {
			t.Errorf("%s %s shows an operator %d %s, want only the title", tc.method, tc.path, others.Code, got)
		}
		if got := h.serve(withToken(request(tc.method, tc.path, tc.body), admin)); !strings.Contains(got.Body.String(), "hunter2") {
			t.Errorf("%s %s shows an admin %d %s, want the words", tc.method, tc.path, got.Code, got.Body)
		}
	}
	if strings.Contains(h.log.String(), "hunter2") {
		t.Errorf("the log has the words: %s", h.log)
	}
	log, logged := testLog()
	log.Info("a change ended", "err", fmt.Errorf("api: %w", refusal))
	if strings.Contains(logged.String(), "hunter2") {
		t.Errorf("a wrapped error logs the words: %s", logged)
	}
}

// A request whose context ended was cut off by a controller that stops, or has
// no client left to read the answer. Neither is a failure of the controller.
func TestWriteProblemOfARequestCutOff(t *testing.T) {
	log, logged := testLog()
	rec := httptest.NewRecorder()
	writeProblem(rec, log, fmt.Errorf("api: read on host h1: %w", context.Canceled))
	decodeProblem(t, rec, 503, errcode.Unavailable)
	if out := logged.String(); !strings.Contains(out, "read on host h1") || strings.Contains(out, "level=ERROR") {
		t.Errorf("logged %q, want the cause and no error", out)
	}

	rec = httptest.NewRecorder()
	writeProblem(rec, log, errcode.Wrap(errcode.LockHeld, context.Canceled, "the plan is being applied"))
	decodeProblem(t, rec, 423, errcode.LockHeld)
}

// TestWriteProblemLogsAnAbsenceAsNoError: a host that is offline or lacks Tailscale is no failure of the controller.
func TestWriteProblemLogsAnAbsenceAsNoError(t *testing.T) {
	for code, isError := range map[errcode.Code]bool{
		errcode.HostOffline: false, errcode.TailscaleUnavailable: false, errcode.HostNoAnswer: false, errcode.ChangeRevertFailed: true,
	} {
		log, logged := testLog()
		writeProblem(httptest.NewRecorder(), log, errcode.New(code, "the cause"))
		if out := logged.String(); !strings.Contains(out, "the cause") || strings.Contains(out, "level=ERROR") != isError {
			t.Errorf("%s: logged %q, want the cause, as an error: %v", code, out, isError)
		}
	}
}

func TestWriteProblemFields(t *testing.T) {
	log, _ := testLog()
	rec := httptest.NewRecorder()
	writeProblem(rec, log, &errcode.Error{Code: errcode.InvalidInput, Detail: "bad",
		Fields: []errcode.FieldError{{Path: "/name", Message: "required"}}})
	p := decodeProblem(t, rec, 422, errcode.InvalidInput)
	if len(p.Errors) != 1 || p.Errors[0].Path != "/name" || p.Errors[0].Message != "required" {
		t.Errorf("errors = %+v", p.Errors)
	}

	rec = httptest.NewRecorder()
	writeProblem(rec, log, errcode.New(errcode.NotFound, "no"))
	decodeProblem(t, rec, 404, errcode.NotFound)
	if strings.Contains(rec.Body.String(), `"errors"`) {
		t.Errorf("a problem without field errors has an errors member: %s", rec.Body)
	}
}

func TestWriteProblemRetryAfter(t *testing.T) {
	log, _ := testLog()
	rec := httptest.NewRecorder()
	err := errcode.Wrap(errcode.RateLimited, &auth.RetryAfterError{After: 90*time.Second + time.Millisecond}, "slow down")
	writeProblem(rec, log, err)
	decodeProblem(t, rec, 429, errcode.RateLimited)
	if got := rec.Header().Get("Retry-After"); got != "91" {
		t.Errorf("Retry-After = %q, want 91", got)
	}

	rec = httptest.NewRecorder()
	writeProblem(rec, log, errcode.New(errcode.NotFound, "no"))
	decodeProblem(t, rec, 404, errcode.NotFound)
	if got := rec.Header().Get("Retry-After"); got != "" {
		t.Errorf("Retry-After on not_found = %q", got)
	}
}

func TestWriteJSON(t *testing.T) {
	log, _ := testLog()
	rec := httptest.NewRecorder()
	writeJSON(rec, log, http.StatusCreated, map[string]int{"n": 1})
	if rec.Code != 201 || rec.Header().Get("Content-Type") != "application/json" || rec.Body.String() != `{"n":1}` {
		t.Errorf("got %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}

	rec = httptest.NewRecorder()
	writeJSON(rec, log, http.StatusOK, struct {
		Output json.RawMessage `json:"output"`
	}{json.RawMessage(`{not json`)})
	decodeProblem(t, rec, 500, errcode.Internal)
}

type decodeTarget struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func TestDecodeBody(t *testing.T) {
	big := `{"name":"` + strings.Repeat("a", MaxBodyBytes) + `"}`
	for _, tc := range []struct {
		name, contentType, body string
		code                    errcode.Code // "" means success
		detail                  string
	}{
		{"valid", "application/json", `{"name":"x","count":2}`, "", ""},
		{"charset parameter", "application/json; charset=utf-8", `{"name":"x"}`, "", ""},
		{"trailing space", "application/json", "{\"name\":\"x\"}\n ", "", ""},
		{"no content type", "", `{"name":"x"}`, errcode.UnsupportedMediaType, "application/json"},
		{"text", "text/plain", `{"name":"x"}`, errcode.UnsupportedMediaType, "application/json"},
		{"too large", "application/json", big, errcode.TooLarge, "1048576"},
		{"empty", "application/json", "", errcode.InvalidJSON, "empty"},
		{"truncated", "application/json", `{"name":`, errcode.InvalidJSON, "ends early"},
		{"malformed", "application/json", `{"name" "x"}`, errcode.InvalidJSON, "byte"},
		{"unknown field", "application/json", `{"name":"x","extra":1}`, errcode.InvalidJSON, `unknown field "extra"`},
		{"wrong type", "application/json", `{"count":"two"}`, errcode.InvalidJSON, `"count"`},
		{"not an object", "application/json", `[1]`, errcode.InvalidJSON, "JSON object"},
		{"two values", "application/json", `{"name":"x"}{"name":"y"}`, errcode.InvalidJSON, "more than one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/x", strings.NewReader(tc.body))
			if tc.contentType != "" {
				r.Header.Set("Content-Type", tc.contentType)
			}
			var dst decodeTarget
			err := decodeBody(httptest.NewRecorder(), r, &dst)
			if tc.code == "" {
				if err != nil || dst.Name != "x" {
					t.Fatalf("err = %v, dst = %+v", err, dst)
				}
				return
			}
			var e *errcode.Error
			if !errors.As(err, &e) || e.Code != tc.code {
				t.Fatalf("err = %v, want code %s", err, tc.code)
			}
			if !strings.Contains(e.Detail, tc.detail) {
				t.Errorf("detail = %q, want it to contain %q", e.Detail, tc.detail)
			}
		})
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		path    string
		tls     bool
		noStore bool
	}{
		{"/api/v1/changes", false, true},
		{"/api", true, true},
		{"/healthz", false, true},
		{"/assets/app.js", true, false},
		{"/", false, false},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.tls {
			r.TLS = &tls.ConnectionState{}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		got := rec.Header()
		want := map[string]string{
			"Content-Security-Policy":    "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'",
			"X-Content-Type-Options":     "nosniff",
			"Referrer-Policy":            "no-referrer",
			"Cross-Origin-Opener-Policy": "same-origin",
		}
		for k, v := range want {
			if got.Get(k) != v {
				t.Errorf("%s: %s = %q, want %q", tc.path, k, got.Get(k), v)
			}
		}
		if hsts := got.Get("Strict-Transport-Security"); (hsts == "max-age=31536000") != tc.tls || (!tc.tls && hsts != "") {
			t.Errorf("%s (tls %v): Strict-Transport-Security = %q", tc.path, tc.tls, hsts)
		}
		if cc := got.Get("Cache-Control"); (cc == "no-store") != tc.noStore {
			t.Errorf("%s: Cache-Control = %q, want no-store %v", tc.path, cc, tc.noStore)
		}
	}
}

func TestRecoverPanics(t *testing.T) {
	cases := []struct {
		name      string
		panicWith func()
		logged    string
		hidden    string
	}{
		{"a value", func() { panic("boom in a handler") }, "panic=string", "boom in a handler"},
		{"a runtime error", func() {
			var v any = "boom"
			_ = v.(int)
		}, "interface conversion: interface {} is string, not int", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log, logged := testLog()
			h := recoverPanics(log, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { c.panicWith() }))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/actions/demo.item.remove/v1/apply", nil))
			p := decodeProblem(t, rec, 500, errcode.Internal)
			if strings.Contains(rec.Body.String(), "boom") || strings.Contains(rec.Body.String(), "interface conversion") ||
				p.Detail != errcode.Internal.Title() {
				t.Errorf("the panic value reached the client: %s", rec.Body)
			}
			for _, want := range []string{c.logged, "goroutine", "/api/v1/actions/demo.item.remove/v1/apply"} {
				if !strings.Contains(logged.String(), want) {
					t.Errorf("log lacks %q: %s", want, logged)
				}
			}
			if c.hidden != "" && strings.Contains(logged.String(), c.hidden) {
				t.Error("the log carries the panic value")
			}
		})
	}
}

func TestRecoverPanicsDropsCookies(t *testing.T) {
	log, _ := testLog()
	h := recoverPanics(log, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, sessionCookie(r, "session-from-a-failed-handler", 0))
		panic("boom after the cookie")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, loginPath, nil))
	decodeProblem(t, rec, 500, errcode.Internal)
	if got := rec.Result().Header.Values("Set-Cookie"); len(got) != 0 {
		t.Errorf("a panicking handler's cookie was sent: %q", got)
	}
}

// TestRecoverPanicsRestoresTheHeaders: the internal answer carries the
// headers set before the handler ran and none the handler added, changed or
// removed.
func TestRecoverPanicsRestoresTheHeaders(t *testing.T) {
	log, _ := testLog()
	h := securityHeaders(recoverPanics(log, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Partial-Result", "half")
		w.Header().Set("Content-Security-Policy", "default-src *")
		w.Header().Del("Cache-Control")
		panic("boom after the headers")
	})))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/changes", nil))
	decodeProblem(t, rec, 500, errcode.Internal)
	got := rec.Result().Header
	if v := got.Values("X-Partial-Result"); len(v) != 0 {
		t.Errorf("the panicking handler's header was sent: %q", v)
	}
	for name, want := range map[string]string{
		"Content-Security-Policy": ContentSecurityPolicy,
		"Cache-Control":           "no-store",
		"X-Content-Type-Options":  "nosniff",
	} {
		if v := got.Get(name); v != want {
			t.Errorf("%s = %q, want %q", name, v, want)
		}
	}
}

func TestRecoverPanicsAfterWriteAborts(t *testing.T) {
	log, logged := testLog()
	h := recoverPanics(log, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		panic("late boom")
	}))
	defer func() {
		v := recover()
		if err, ok := v.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
			t.Errorf("recovered %v, want http.ErrAbortHandler", v)
		}
		if !strings.Contains(logged.String(), "api: handler panic") || strings.Contains(logged.String(), "late boom") {
			t.Errorf("log lacks the panic or carries its value: %s", logged)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/changes", nil))
}

func TestRecoverPanicsPassesAbort(t *testing.T) {
	log, logged := testLog()
	h := recoverPanics(log, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer func() {
		v := recover()
		if err, ok := v.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
			t.Errorf("recovered %v, want http.ErrAbortHandler", v)
		}
		if logged.Len() != 0 {
			t.Errorf("an abort was logged: %s", logged)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}
