package firewall

import (
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

func pdLines(lines []core.DiffLine) []string {
	var out []string
	for _, l := range lines {
		out = append(out, l.Text)
	}
	return out
}

// TestPlanNamesThePortsOfAnEnable: the plan of turning UFW on names the listening
// port that no rule opens, and leaves out one that only the host itself reaches.
func TestPlanNamesThePortsOfAnEnable(t *testing.T) {
	h := newE2EHost(t, "fresh", "fresh")
	f := h.fw()
	f.d.sockets = func() ([]netstat.Socket, error) {
		return []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:8000", "caddy"), xvSocket(netstat.ProtoTCP, "[::]:8000", "caddy"),
			xvSocket(netstat.ProtoTCP, "127.0.0.1:5432", "postgres")}, nil
	}
	for _, c := range []struct {
		def  core.ActionDef
		want []string
	}{
		{f.stateEnable(), []string{"UFW disabled", "UFW enabled", "port 8000/tcp (caddy) closes"}},
		{f.stateDisable(), nil},
	} {
		out, err := c.def.Handler.Plan(t.Context(), h.env(), []byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := pdLines(out.Diff); !slices.Equal(got, c.want) {
			t.Errorf("plan %q, want %q", got, c.want)
		}
	}
}

func TestPortChanges(t *testing.T) {
	row := func(port uint16, process, internet, private string) ExposureRow {
		return ExposureRow{Proto: "tcp", Port: port, Process: process, Classes: []exposure.Verdict{
			{Class: "internet", Verdict: internet}, {Class: "private", Verdict: private}, {Class: "localhost", Verdict: "open"}}}
	}
	container := func(internet string) ExposureRow {
		r := row(8080, "", internet, "open")
		r.Container = &ExposureContainer{Name: "web"}
		return r
	}
	before := []ExposureRow{row(1, "a", "open", "open"), row(2, "b", "filtered", "closed"), row(3, "c", "open", "open"), row(4, "", "open", "open"),
		row(5, "e", "open", "open"), row(6, "f", "unknown", "unknown"), row(7, "g", "open", "open"), row(7, "g", "open", "open"),
		row(8, "h", "partial", "open"), container("open")}
	after := []ExposureRow{row(1, "a", "filtered", "closed"), row(2, "b", "open", "open"), row(3, "c", "filtered", "open"), row(4, "", "partial", "open"),
		row(5, "e", "unknown", "filtered"), row(6, "f", "open", "open"), row(7, "g", "filtered", "filtered"), row(7, "g", "open", "open"),
		row(8, "h", "open", "open"), container("filtered")}
	want := []string{"port 1/tcp (a) closes", "port 2/tcp (b) opens to everyone", "port 3/tcp (c) closes for the internet", "port 4/tcp stays open to fewer addresses",
		"port 5/tcp (e) stays open to fewer addresses", "port 7/tcp (g) stays open to fewer addresses", "port 8/tcp (h) opens to everyone"}
	if got := pdLines(portChanges(before, after, true)); !slices.Equal(got, want) {
		t.Errorf("without the published ports\n%q\nwant\n%q", got, want)
	}
	if got := pdLines(portChanges(before, after, false)); !slices.Equal(got, append(want, "port 8080/tcp (web) closes for the internet")) {
		t.Errorf("with the published ports\n%q", got)
	}
	var many, shut []ExposureRow
	for i := range uint16(maxPortLines + 5) {
		many, shut = append(many, row(100+i, "x", "open", "open")), append(shut, row(100+i, "x", "filtered", "filtered"))
	}
	if got := pdLines(portChanges(many, shut, false)); len(got) != maxPortLines+1 || got[maxPortLines] != "and 5 more ports close or open" {
		t.Errorf("many ports: %d lines, the last %q", len(got), got[len(got)-1])
	}
}

// TestPortChangesByFamily: a change of one address family alone says so, and what is
// left of the other one.
func TestPortChangesByFamily(t *testing.T) {
	row := func(port uint16, family, internet, private string) ExposureRow {
		return ExposureRow{Proto: "tcp", Port: port, Family: family, Process: "x", Classes: []exposure.Verdict{
			{Class: "internet", Verdict: internet}, {Class: "private", Verdict: private}}}
	}
	before := []ExposureRow{row(1, "v4", "open", "open"), row(1, "v6", "open", "open"), row(2, "v4", "open", "open"), row(2, "v6", "open", "open"),
		row(3, "v4", "filtered", "partial"), row(3, "v6", "filtered", "open"), row(4, "v4", "open", "open"), row(4, "v6", "filtered", "filtered"),
		row(5, "v4", "filtered", "filtered"), row(5, "v6", "open", "open")}
	after := []ExposureRow{row(1, "v4", "open", "open"), row(1, "v6", "filtered", "filtered"), row(2, "v4", "filtered", "filtered"), row(2, "v6", "filtered", "filtered"),
		row(3, "v4", "filtered", "open"), row(3, "v6", "filtered", "open"), row(4, "v4", "partial", "open"), row(4, "v6", "filtered", "filtered"),
		row(5, "v4", "open", "open"), row(5, "v6", "filtered", "open")}
	want := []string{"port 1/tcp (x) closes over IPv6, stays open to everyone over IPv4", "port 2/tcp (x) closes",
		"port 3/tcp (x) opens to more addresses over IPv4, stays open over IPv6", "port 4/tcp (x) stays open to fewer addresses",
		"port 5/tcp (x) opens to everyone over IPv4 and closes for the internet over IPv6"}
	if got := pdLines(portChanges(before, after, false)); !slices.Equal(got, want) {
		t.Errorf("%q\nwant\n%q", got, want)
	}
}

func TestUnfilteredPorts(t *testing.T) {
	row := func(port uint16, process, container, internet string) ExposureRow {
		r := ExposureRow{Proto: "tcp", Port: port, Process: process, Classes: []exposure.Verdict{{Class: "internet", Verdict: internet}}}
		if container != "" {
			r.Container = &ExposureContainer{Name: container}
		}
		return r
	}
	rows := []ExposureRow{row(22, "sshd", "", "open"), row(8080, "", "web", "open"), row(8080, "", "web", "open"), row(8081, "", "db", "filtered")}
	want := []string{"UFW does not filter the ports that Docker publishes, so these stay open to everyone: 8080/tcp (web). Turn on the Docker integration to filter them"}
	if got := pdLines(unfiltered(rows)); !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if got := unfiltered(rows[:1]); got != nil {
		t.Errorf("%q for a host that publishes nothing", pdLines(got))
	}
}
