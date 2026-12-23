package wireguard

import (
	"strings"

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
func unitText(name string) string {
	command := paths.Production().Binary() + " agent wireguard "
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
		"ExecStart=" + command + "up " + name,
		"ExecStop=" + command + "down " + name,
		"TimeoutStartSec=30s",
		"Restart=on-failure",
		"RestartSec=20s",
		"",
		"[Install]",
		"WantedBy=multi-user.target",
		"",
	}, "\n")
}
