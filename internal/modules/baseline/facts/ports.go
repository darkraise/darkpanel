package facts

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/install"
	"github.com/darkraise/darkpanel/internal/modules/users"
)

func (d *deps) readListeners(_ context.Context, env core.Env, _ Input) (reading, error) {
	sockets, err := d.sockets()
	if err != nil {
		return reading{}, err
	}
	accounts, _, err := d.accounts(env.Clock.Now())
	if err != nil {
		return reading{}, err
	}
	// The controller's sockets belong to its own account, the agent's to root.
	// Another account can start the program, but not make the socket theirs.
	owner := map[uint32]bool{0: true}
	if i := slices.IndexFunc(accounts, func(a users.AccountFact) bool { return a.Name == install.ServiceUser }); i >= 0 {
		owner[uint32(accounts[i].UID)] = true //nolint:gosec // G115: a user id of /etc/passwd
	}
	out := []Listener{}
	for _, s := range sockets {
		if !s.Listening() || s.Local.Port() == 0 {
			continue
		}
		l := Listener{Proto: string(s.Proto), Addr: s.Local.Addr().Unmap().String(), Port: int(s.Local.Port()), Own: owner[s.UID] && len(s.Processes) > 0}
		var names []string
		for _, p := range s.Processes {
			if !slices.Contains(names, p.Comm) {
				names = append(names, p.Comm)
			}
			l.Systemd = l.Systemd || p.PID == 1
			l.Own = l.Own && d.process(p.PID).own
		}
		l.Process = strings.Join(names, ", ")
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b Listener) int {
		return cmp.Or(cmp.Compare(a.Proto, b.Proto), cmp.Compare(a.Port, b.Port), cmp.Compare(a.Addr, b.Addr), cmp.Compare(a.Process, b.Process))
	})
	out = slices.Compact(out) // a program can open one port several times
	got := reading{cut: len(out) > MaxListeners}
	out = out[:min(len(out), MaxListeners)]
	got.set = func(f *Facts) { f.Listeners = out }
	return got, nil
}

func (d *deps) readExposure(ctx context.Context, env core.Env, _ Input) (reading, error) {
	view, err := d.exposure(ctx, env)
	return reading{set: func(f *Facts) { f.Exposure = &view }}, err
}
