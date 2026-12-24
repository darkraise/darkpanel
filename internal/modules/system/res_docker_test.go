package system

import (
	"context"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/platform"
)

// dockerSocketUnits has systemd at Docker's socket in the state sub.
type dockerSocketUnits struct {
	core.Units
	sub string
}

func (u dockerSocketUnits) State(_ context.Context, name string) (core.UnitState, error) {
	if name == firewall.DockerSocket {
		return core.UnitState{SubState: u.sub}, nil
	}
	return core.UnitState{}, nil
}

// TestDockerStateOfAStoppedDocker: the System page repeats this read, and a connection
// would start a Docker that somebody has stopped. The fake would answer.
func TestDockerStateOfAStoppedDocker(t *testing.T) {
	h := newSysHost(t)
	h.installed(dockerPackages...)
	h.dockerDaemon(true)
	h.run("/usr/bin/apt-cache policy -- docker-ce", "", 0)
	for sub, runs := range map[string]bool{"running": true, "listening": false} {
		env := h.env()
		env.Units = platform.ScopeUnits(dockerSocketUnits{sub: sub}, h.mod().Manifest())
		st, err := h.mod().dockerState(t.Context(), env)
		if err != nil || !strings.HasPrefix(st.State, "docker-ce") || st.Running == nil || *st.Running != runs || (st.Containers != nil) != runs {
			t.Errorf("a socket that is %s: %+v, %v; want Docker running: %t", sub, st, err, runs)
		}
		if line, told := h.mod().restartLine(t.Context(), env, Sim{Ops: []SimOp{{Kind: "Inst", Name: "docker-ce", From: "1", To: "2"}}}); told != runs {
			t.Errorf("a socket that is %s: an upgrade's plan says %q", sub, line.Text)
		}
	}
}
