package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// TestProblemLogsAnAbsenceOnce: a page or the controller asks a host without Tailscale again and again. That is no error
// of the agent and must not fill its log.
func TestProblemLogsAnAbsenceOnce(t *testing.T) {
	var buf bytes.Buffer
	h := &handler{cfg: Config{Log: slog.New(slog.NewTextHandler(&buf, nil))}}
	logged := func(err error) string {
		buf.Reset()
		h.writeProblem(httptest.NewRecorder(), err)
		return buf.String()
	}
	absent := errcode.New(errcode.TailscaleUnavailable, "tailscaled does not answer on its socket")
	if out := logged(absent); !strings.Contains(out, "level=INFO") || !strings.Contains(out, "tailscaled does not answer") {
		t.Errorf("the first refusal logged %q, want its cause at the level INFO", out)
	}
	if out := logged(absent); out != "" {
		t.Errorf("the same refusal logged %q again", out)
	}
	if out := logged(errcode.New(errcode.TailscaleUnavailable, "the node is not logged in")); !strings.Contains(out, "not logged in") {
		t.Errorf("another reason logged %q", out)
	}
	if out := logged(absent); out == "" {
		t.Error("a reason that came back was not logged")
	}
	for range 2 {
		if out := logged(errors.New("disk full")); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "disk full") {
			t.Errorf("a failure of the agent logged %q, want an error each time", out)
		}
	}
}

// TestProblemOfACallerThatWentIsNoError: a browser that leaves a page while it
// reads is no fault of the agent.
func TestProblemOfACallerThatWentIsNoError(t *testing.T) {
	var buf bytes.Buffer
	h := &handler{cfg: Config{Log: slog.New(slog.NewTextHandler(&buf, nil))}}
	rec := httptest.NewRecorder()
	h.writeProblem(rec, fmt.Errorf("docker: list the containers: %w", context.Canceled))
	if strings.Contains(buf.String(), "level=ERROR") || rec.Code != errcode.Unavailable.Status() || strings.Contains(rec.Body.String(), "canceled") {
		t.Errorf("logged %q, answered %d %s", buf.String(), rec.Code, rec.Body)
	}
}

func TestAbsencesRepeatAfterAnHour(t *testing.T) {
	var a absences
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, step := range []struct {
		after time.Duration
		want  bool
	}{{0, true}, {absenceRepeat - time.Second, false}, {time.Second, true}, {time.Second, false}} {
		now = now.Add(step.after)
		if got := a.news(errcode.TailscaleUnavailable, "absent", now); got != step.want {
			t.Errorf("after %s: news = %v, want %v", step.after, got, step.want)
		}
	}
}
