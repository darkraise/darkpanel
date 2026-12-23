package exposure

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
)

// neInput is a recorded host whose Docker keeps its rules in nftables, reached
// from the internet by ext0. edit changes the text of a table: "filter", or
// "docker" and "gate" of nft, of which one it leaves empty is not there.
func neInput(t *testing.T, system string, family fwstate.Family, edit func(table, text string) string) Input {
	t.Helper()
	dir := filepath.Join("../dockerfw/testdata/nftables", system)
	st := fwstate.Loaded{NFT: &fwstate.DockerNFT{}}
	rules, docker := &st.V4, "ip-docker-bridges"
	if family == fwstate.V6 {
		rules, docker = &st.V6, "ip6-docker-bridges"
	}
	*rules = stRecorded(t, dir, family, nil)
	table := func(name, file string) []byte {
		data, err := os.ReadFile(filepath.Join(dir, file)) //nolint:gosec // G304: a recording under testdata
		if err != nil {
			t.Fatal(err)
		}
		text := edit(name, string(data))
		if name != "gate" && text == "" {
			t.Fatalf("no table %s", name)
		}
		return []byte(text)
	}
	*(*rules).Table("filter") = *stParse(t, string(table("filter", "save/nft-"+string(family)+"-filter.txt"))).Table("filter")
	loaded.SetDocker(st.NFT, family, table("docker", "nft/"+docker+".txt"), nil)
	if gate := table("gate", "nft/inet-darkpanel_docker.txt"); len(gate) > 0 {
		loaded.SetGate(st.NFT, gate, nil)
	}
	return Input{
		Rules: st.Evaluated(family, true), Family: family, Private: exPrivate(),
		Ifaces: stIfaces(stLo, "ext0 203.0.113.1 2001:db8:1::1 default", "docker0 172.17.0.1 docker", "dpcustom 172.30.0.1 docker"),
		Route: func(p fwstate.Packet) (string, string, error) {
			for prefix, bridge := range map[string]string{"172.17.0.0/16": "docker0", "172.30.0.0/24": "dpcustom"} {
				if netip.MustParsePrefix(prefix).Contains(p.Dst) {
					return "forward", bridge, nil
				}
			}
			return "", "", fmt.Errorf("no route to %s", p.Dst)
		},
	}
}

func neRecorded(_, text string) string { return text }

// neAlone leaves Docker alone: no table of Darkpanel's, no line for its mark, and
// a UFW that lets routed traffic pass by default.
func neAlone(table, text string) string {
	switch table {
	case "gate":
		return ""
	case "filter":
		return strings.NewReplacer("-A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT\n", "", ":FORWARD DROP", ":FORWARD ACCEPT",
			"COMMIT", "-A ufw-track-forward -p tcp -m conntrack --ctstate NEW -j ACCEPT\nCOMMIT").Replace(text)
	}
	return text
}

// TestStrangerOnNFTables: a port that Darkpanel's rule opens is Darkpanel's, and
// one that Docker alone lets in is Docker's. A rule of Docker's that nobody can
// read leaves its port unknown and says so.
func TestStrangerOnNFTables(t *testing.T) {
	unread := func(table, text string) string {
		if table == "docker" {
			return strings.Replace(text, `iifname != "docker0" tcp dport 8080 `, `iifname != "docker0" tcp dport 8080 ip dscp cs1 `, 1)
		}
		return text
	}
	noLine := func(table, text string) string {
		if table == "filter" {
			return strings.Replace(text, "-A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT\n", "", 1)
		}
		return text
	}
	for _, tt := range []struct {
		name   string
		edit   func(table, text string) string
		target string
		want   string
	}{
		{"allowed by Darkpanel", neRecorded, "tcp 0.0.0.0 8080", "open darkpanel"},
		{"not allowed by Darkpanel", neRecorded, "tcp 0.0.0.0 9090", "refused darkpanel"},
		{"served by docker-proxy, allowed in UFW", neRecorded, "tcp :: 8080", "open ufw"},
		{"UFW lacks the line for the mark", noLine, "tcp 0.0.0.0 8080", "refused policy"},
		{"Docker alone", neAlone, "tcp 0.0.0.0 9090", "open docker"},
		{"SSH beside Docker alone", neAlone, "tcp 0.0.0.0 22", "open ufw"},
		{"a rule of Docker's nobody can read", unread, "tcp 0.0.0.0 8080", "unknown"},
		{"another port beside it", unread, "tcp 0.0.0.0 8082", "open darkpanel"},
	} {
		f := strings.Fields(tt.target)
		target := Target{Proto: f[0], Addr: netip.MustParseAddr(f[1])}
		if _, err := fmt.Sscan(f[2], &target.Port); err != nil {
			t.Fatal(err)
		}
		family := fwstate.V6
		if target.Addr.Is4() {
			family = fwstate.V4
		}
		for _, system := range stSystems {
			v := stInternet(t, neInput(t, system, family, tt.edit), target)
			if got := strings.TrimSpace(v.Stranger + " " + v.Origin); got != tt.want {
				t.Errorf("%s, %s: %s (by %s, note %q), want %s", system, tt.name, got, v.DecidedBy, v.Note, tt.want)
			}
			if unknown := v.Stranger == StrangerUnknown; unknown != strings.Contains(v.Note, `nft statement "ip dscp"`) {
				t.Errorf("%s, %s: the note is %q", system, tt.name, v.Note)
			}
		}
	}
}

// TestDefaultsOnNFTables: beside Docker's table and Darkpanel's a port and a
// forwarded packet that no rule names meet UFW's policies.
func TestDefaultsOnNFTables(t *testing.T) {
	for _, system := range stSystems {
		for _, family := range []fwstate.Family{fwstate.V4, fwstate.V6} {
			if got := Defaults(neInput(t, system, family, neRecorded)); got.In != StrangerRefused || got.Forward != StrangerRefused {
				t.Errorf("%s %s: %+v, want both refused", system, family, got)
			}
		}
		if got := Defaults(neInput(t, system, fwstate.V4, neAlone)); got.In != StrangerRefused || got.Forward != StrangerOpen {
			t.Errorf("%s, UFW lets routed traffic pass: %+v, want that open", system, got)
		}
	}
}
