package api

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// An error in the agent's log is a fault of the agent. A service of the host
// that does not run is none.
func TestProblemLogLevel(t *testing.T) {
	for want, err := range map[string]error{
		"level=WARN":  errcode.New(errcode.TailscaleUnavailable, "tailscaled does not answer on its socket"),
		"level=ERROR": errors.New("boom"),
	} {
		var log bytes.Buffer
		h := &handler{cfg: Config{Log: slog.New(slog.NewTextHandler(&log, nil))}}
		h.writeProblem(httptest.NewRecorder(), err)
		if !strings.Contains(log.String(), want) || !strings.Contains(log.String(), "api: request failed") {
			t.Errorf("%v is logged as %q, want %s", err, log.String(), want)
		}
	}
}
