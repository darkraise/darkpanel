package wireguard

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/paths"
)

const (
	unitPrefix  = "darkpanel-wg-"
	unitPattern = `^darkpanel-wg-[a-z][a-z0-9-]{0,11}\.service$`
)

func unitName(name string) string { return unitPrefix + name + ".service" }

// unitText is the unit that brings the interface of the network name up at
// boot and takes it down at a stop.
//
// UFW starts before network-pre.target, so the rules are there first. Docker
// comes after, because a container that is published on the address of the
// interface does not start without it. The unit has no place before
// network.target: systemd mounts what comes over the network after it, and where
// a directory that the unit needs is such a mount, it would break the circle by
// leaving the mount out. There is no limit to the tries: it would also refuse a
// start by hand, and a port that is taken for a minute at boot would keep the
// network down.
//
// While the interface is there, the host passes nothing on that comes out of the
// tunnel. UFW by itself lets pings through, and Docker before version 28 lets
// everybody reach a published port at the container's own address, one that is
// published on 127.0.0.1 too. The rule stands in the raw table, which a packet to
// a published port of the host passes before Docker sends it on to the container,
// and which neither UFW nor Docker empties. A host without iptables goes without.
func unitText(name string) string {
	command := paths.Production().Binary() + " agent wireguard "
	rule := func(verb string) string {
		return "-/usr/sbin/iptables -w 5 -t raw " + verb + " PREROUTING -i " + mesh.Interface(name) + " -m addrtype ! --dst-type LOCAL -j DROP"
	}
	return strings.Join([]string{
		"# Written by Darkpanel; change the network in Darkpanel.",
		"[Unit]",
		"Description=Darkpanel WireGuard network " + name,
		"Wants=network-pre.target",
		"After=network-pre.target",
		"Before=docker.service darkpanel-agent.service",
		"RequiresMountsFor=/var/lib/darkpanel /etc/darkpanel /usr/local/lib/darkpanel",
		"StartLimitIntervalSec=0",
		"",
		"[Service]",
		"Type=oneshot",
		"RemainAfterExit=yes",
		"ExecStartPre=" + rule("-I"),
		"ExecStart=" + command + "up " + name,
		"ExecStop=" + command + "down " + name,
		"ExecStopPost=" + rule("-D"),
		"TimeoutStartSec=30s",
		"Restart=on-failure",
		"RestartSec=20s",
		"",
		"[Install]",
		"WantedBy=multi-user.target",
		"",
	}, "\n")
}

// unit is the boot unit of a network as the host has it.
type unit struct {
	text   string // of its file, empty without one
	atBoot bool   // systemd starts it at boot
	active bool
}

// placed reports whether u brings the interface of the network name back after
// a restart, and saves where its peers are before one.
func (u unit) placed(name string) bool { return u.text == unitText(name) && u.atBoot && u.active }

func (h host) unit(ctx context.Context, env core.Env, name string) (unit, error) {
	st, err := env.Units.State(ctx, unitName(name))
	if err != nil {
		return unit{}, fmt.Errorf("wireguard: read the state of %s: %w", unitName(name), err)
	}
	return unit{
		text:   h.text(filepath.Join(core.UnitSetDir, unitName(name))),
		atBoot: h.has(filepath.Join(core.UnitSetDir, "multi-user.target.wants", unitName(name))),
		active: st.ActiveState == "active",
	}, nil
}

const (
	unitTime = 10 * time.Second // that a unit may take to start or to stop
	unitPoll = 100 * time.Millisecond
)

// settled waits until systemd has done what it was asked of the unit name.
func settled(ctx context.Context, env core.Env, name string) (core.UnitState, error) {
	ctx, cancel := context.WithTimeout(ctx, unitTime)
	defer cancel()
	for {
		st, err := env.Units.State(ctx, name)
		if err != nil || st.PendingJob == "" {
			return st, err
		}
		select {
		case <-ctx.Done():
			return st, errcode.Wrap(errcode.Unavailable, ctx.Err(), fmt.Sprintf("systemd did not finish the %s of %s within %s", st.PendingJob, name, core.InWords(unitTime)))
		case <-time.After(unitPoll):
		}
	}
}

func unitFiles(env core.Env) (core.UnitSetWriter, error) {
	w, ok := env.Files.(core.UnitSetWriter)
	if !ok {
		return nil, errors.New("wireguard: the file writer cannot write unit sets")
	}
	return w, nil
}

// startAtBoot puts the unit of the network name in place, which is u now, and
// starts it. The start finds an interface that is up and changes nothing, but
// only a unit that runs takes the interface down again at a stop.
func (h host) startAtBoot(ctx context.Context, env core.Env, name string, u unit) error {
	service := unitName(name)
	if u.placed(name) {
		return nil
	}
	if u.text != unitText(name) {
		w, err := unitFiles(env)
		if err != nil {
			return err
		}
		if err := w.WriteUnitInSet(ctx, ID, service, []byte(unitText(name))); err != nil {
			return err
		}
	}
	// Also for a file that is as it should be: the agent may have stopped
	// before systemd was told of it.
	if err := env.Units.Reload(ctx); err != nil {
		return err
	}
	if !u.atBoot {
		if err := env.Units.Enable(ctx, service); err != nil {
			return err
		}
	}
	if u.active {
		return nil
	}
	if err := env.Units.Start(ctx, service); err != nil {
		return err
	}
	st, err := settled(ctx, env, service)
	if err == nil && st.ActiveState != "active" {
		err = errcode.New(errcode.Unavailable, fmt.Sprintf("the network works, but %s did not start and is %s (%s). Its journal says why: journalctl -u %[1]s",
			service, st.ActiveState, st.SubState))
	}
	return err
}

// stop ends the unit of the network name, which is u now, and with it the
// interface, and keeps it off at boot. A unit without a file has nothing that
// systemd could turn off.
func stop(ctx context.Context, env core.Env, name string, u unit) error {
	service := unitName(name)
	st, err := env.Units.State(ctx, service)
	if err != nil {
		return fmt.Errorf("wireguard: read the state of %s: %w", service, err)
	}
	if st.ActiveState != "inactive" {
		if err := env.Units.Stop(ctx, service); err != nil {
			return err
		}
		// Its command saves the addresses of the peers, which are removed next.
		if _, err := settled(ctx, env, service); err != nil {
			return err
		}
	}
	if u.text == "" {
		return nil
	}
	return env.Units.Disable(ctx, service)
}

// dropUnit deletes the unit of the network name, which has stopped.
func dropUnit(ctx context.Context, env core.Env, name string) error {
	w, err := unitFiles(env)
	if err != nil {
		return err
	}
	if err := w.RemoveUnitInSet(ctx, ID, unitName(name)); err != nil {
		return err
	}
	// systemd goes on listing a failed unit after its file is gone.
	if st, err := env.Units.State(ctx, unitName(name)); err == nil && st.ActiveState == "failed" {
		if err := env.Units.ResetFailed(ctx, unitName(name)); err != nil {
			env.Log.Warn("wireguard: clear the failed state of a removed unit", "network", name, "error", err)
		}
	}
	return env.Units.Reload(ctx)
}
