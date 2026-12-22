package facts

import (
	"context"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
)

// SSHSocket is the unit that listens for SSH where systemd starts sshd. The
// module's manifest declares it, so that the read may ask for its state.
const SSHSocket = "ssh.socket"

// budget is the read's time budget, its ApplyTimeout.
const budget = 90 * time.Second

// Ref names the read by which the controller gets a host's facts.
func Ref() core.ActionRef { return core.ActionRef{Name: "baseline.host.facts", Version: 1} }

// Action is baseline.host.facts. It declares Refreshes for its time budget
// alone: it writes nothing.
func Action() core.ActionDef {
	return core.DefineRead[Input, Facts](core.ActionSpec{
		Name: Ref().Name, Version: Ref().Version, Side: core.SideAgent, MinScope: core.ScopeAdmin,
		Refreshes: true, ApplyTimeout: budget,
		Summary: "Read what the security check judges: SSH, accounts, package sources, ports, containers, files that root runs and kernel settings. It changes nothing.",
	}, reader{})
}

type reader struct{}

// Read names every part as failed, because none has a reader.
func (reader) Read(_ context.Context, _ core.Env, in Input) (Facts, error) {
	out := Facts{Failed: []Gap{}, Cut: []string{}, Accounts: []Account{}, Sudo: []SudoRule{}, Packages: []Package{},
		Listeners: []Listener{}, Files: []File{}, Secrets: []File{}, Sysctls: []Sysctl{}}
	for _, part := range Parts() {
		if part != PartExposure || in.Exposure {
			out.Failed = append(out.Failed, Gap{Part: part, Reason: "This version of Darkpanel does not read it."})
		}
	}
	return out, nil
}
