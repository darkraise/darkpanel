package wireguard

import (
	"regexp"
	"testing"
)

// TestUnitText: the unit comes up without a network, after UFW and before
// Docker and the agent, and tries on without a limit.
func TestUnitText(t *testing.T) {
	const want = `# Written by Darkpanel; change the network in Darkpanel.
[Unit]
Description=Darkpanel WireGuard network office
Wants=network-pre.target
After=network-pre.target
Before=network.target docker.service darkpanel-agent.service
RequiresMountsFor=/var/lib/darkpanel /etc/darkpanel /usr/local/lib/darkpanel
StartLimitIntervalSec=0

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/lib/darkpanel/darkpanel agent wireguard up office
ExecStop=/usr/local/lib/darkpanel/darkpanel agent wireguard down office
TimeoutStartSec=30s
Restart=on-failure
RestartSec=30s

[Install]
WantedBy=multi-user.target
`
	if got := unitText("office"); got != want {
		t.Errorf("the unit is\n%s\nwant\n%s", got, want)
	}
}

func TestFileNames(t *testing.T) {
	unit, files := regexp.MustCompile(unitPattern), regexp.MustCompile(recordPattern)
	for _, name := range []string{"a", "office", "twelve-chars"} {
		if !unit.MatchString(unitName(name)) || !files.MatchString(recordFile(name)) || !files.MatchString(seenFile(name)) {
			t.Errorf("the module does not declare its files of the network %s", name)
		}
	}
	for _, s := range []string{"darkpanel-wg-.service", "darkpanel-wg-thirteenchars.service", "darkpanel-wg-a.timer", "darkpanel-job-a.service"} {
		if unit.MatchString(s) {
			t.Errorf("the module declares the unit %s", s)
		}
	}
	for _, s := range []string{".json", "office.txt", "office.old.json", "../office.json"} {
		if files.MatchString(s) {
			t.Errorf("the module declares the file %s", s)
		}
	}
}
