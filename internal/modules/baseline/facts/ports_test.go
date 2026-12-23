package facts

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/users"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

func TestListeners(t *testing.T) {
	h := newHost(t)
	h.accounts = []users.AccountFact{{Name: "root"}, {Name: "darkpanel", UID: 997}, {Name: "deploy", UID: 1000}}
	h.procs = map[int]process{1: {comm: "systemd"}, 10: {comm: "darkpanel", own: true}, 11: {comm: "darkpanel"}, 20: {comm: "dockerd"}, 21: {comm: "nginx"}, 22: {comm: "nginx"}}
	h.listen(netstat.ProtoTCP, "0.0.0.0:8443", 997, 10)
	h.listen(netstat.ProtoTCP, "[::]:8444", 0, 10)
	h.listen(netstat.ProtoTCP, "[::ffff:192.0.2.10]:8445", 1000, 10) // started by deploy
	h.listen(netstat.ProtoTCP, "0.0.0.0:8446", 0, 11)                // another program of that name
	h.listen(netstat.ProtoTCP, "0.0.0.0:8447", 0, 10, 21)
	h.listen(netstat.ProtoTCP, "0.0.0.0:2375", 0, 1, 20)
	h.listen(netstat.ProtoTCP, "0.0.0.0:80", 0, 21, 22)
	h.listen(netstat.ProtoTCP, "0.0.0.0:80", 0, 22, 21)
	h.listen(netstat.ProtoTCP, "127.0.0.1:631", 0)
	h.listen(netstat.ProtoUDP, "0.0.0.0:68", 0, 1)
	h.sockets = append(h.sockets, netstat.Socket{Proto: netstat.ProtoTCP, State: netstat.StateEstablished, Local: netip.MustParseAddrPort("192.0.2.10:40000"), Processes: h.sockets[0].Processes})
	f, got := h.read(PartListeners, testEnv(t), Input{})
	var lines []string
	for _, l := range f.Listeners {
		lines = append(lines, fmt.Sprintf("%s %s %d %s own=%t systemd=%t", l.Proto, l.Addr, l.Port, l.Process, l.Own, l.Systemd))
	}
	want := []string{
		"tcp 0.0.0.0 80 nginx own=false systemd=false", "tcp 127.0.0.1 631  own=false systemd=false", "tcp 0.0.0.0 2375 systemd, dockerd own=false systemd=true",
		"tcp 0.0.0.0 8443 darkpanel own=true systemd=false", "tcp :: 8444 darkpanel own=true systemd=false", "tcp 192.0.2.10 8445 darkpanel own=false systemd=false",
		"tcp 0.0.0.0 8446 darkpanel own=false systemd=false", "tcp 0.0.0.0 8447 darkpanel, nginx own=false systemd=false", "udp 0.0.0.0 68 systemd own=false systemd=true",
	}
	if !slices.Equal(lines, want) || got.cut {
		t.Errorf("listeners\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestExposure(t *testing.T) {
	h := newHost(t)
	h.exposure = firewall.ExposureView{UFW: "missing"}
	r := newReader(h.deps())
	for _, asked := range []bool{false, true} {
		f, err := r.Read(t.Context(), testEnv(t), Input{Exposure: asked})
		if err != nil {
			t.Fatal(err)
		}
		if _, missing := gap(f, PartExposure); missing || (f.Exposure != nil) != asked || asked && f.Exposure.UFW != "missing" {
			t.Errorf("asked for: %t; exposure %+v, failed %+v", asked, f.Exposure, f.Failed)
		}
	}
}

// A process is told by the file that it runs: a program of the same name, or
// one with the same path in a container, is another.
func TestProcessAt(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	write := func(name string) {
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(bin, "sshd"))
	add := func(dir, program, comm string) {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(program, filepath.Join(root, dir, "exe")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "comm"), []byte(comm), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Each link leads to a file beside it, as each container has its own.
	add("self", "darkpanel", "")
	add("10", "darkpanel", "darkpanel\n")
	add("14", "darkpanel", "darkpanel\n")
	write(filepath.Join(root, "self", "darkpanel"))
	write(filepath.Join(root, "14", "darkpanel"))
	if err := os.Link(filepath.Join(root, "self", "darkpanel"), filepath.Join(root, "10", "darkpanel")); err != nil {
		t.Fatal(err)
	}
	add("11", filepath.Join(bin, "sshd")+" (deleted)", "a) b (c\n")
	add("12", filepath.Join(bin, "gone"), "gone\n")
	for pid, want := range map[int]process{
		10: {comm: "darkpanel", program: "darkpanel", own: true},
		14: {comm: "darkpanel", program: "darkpanel"},
		11: {comm: "a) b (c", program: filepath.Join(bin, "sshd")},
		12: {comm: "gone", program: filepath.Join(bin, "gone")},
		13: {},
	} {
		if got := processAt(root, pid); got != want {
			t.Errorf("process %d: %+v, want %+v", pid, got, want)
		}
	}
}
