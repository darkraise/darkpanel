package loaded

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
)

func dkRecorded(t *testing.T, table string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../dockerfw/testdata/nftables/debian-12/nft", table+".txt")) //nolint:gosec // G304: a recording under testdata
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// dkRunner answers with a recorded host that has UFW and Docker's tables, and
// with one of a swarm.
func dkRunner(t *testing.T) *ldRunner {
	t.Helper()
	x := ldGolden(t, "debian-12", "rules")
	x.answers["/usr/sbin/nft list tables"] = ldResult{out: "table ip filter\ntable ip docker-bridges\ntable ip6 docker-bridges\ntable inet darkpanel_docker\ntable ip docker-overlay\n"}
	for args, file := range map[string]string{"ip docker-bridges": "ip-docker-bridges", "ip6 docker-bridges": "ip6-docker-bridges", "inet darkpanel_docker": "inet-darkpanel_docker"} {
		x.answers["/usr/sbin/nft list table "+args] = ldResult{out: dkRecorded(t, file)}
	}
	return x
}

func dkRead(t *testing.T, x *ldRunner) fwstate.Loaded {
	t.Helper()
	st, err := fhReader(true).read(context.Background(), ldEnv(x, nil), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// dkPublished is what st does with a connection from the internet to port 8080,
// which Docker publishes.
func dkPublished(st fwstate.Loaded) fwstate.Result {
	p := fwstate.Packet{Family: fwstate.V4, Path: "input", InIface: "ext0", Src: netip.MustParseAddr("198.51.100.7"), Dst: netip.MustParseAddr("203.0.113.1"), SrcPort: 40000, DstPort: 8080, Proto: "tcp", CtState: "NEW"}
	return eval.Evaluate(st.Evaluated(fwstate.V4, true), p, func(fwstate.Packet) (string, string, error) { return "forward", "docker0", nil })
}

// TestNFTListLimit: a listing of 5 MiB is read. One that nft does not finish,
// for its length or for an error, costs that table alone: what it may decide is
// unknown, and UFW's rules are there.
func TestNFTListLimit(t *testing.T) {
	x := dkRunner(t)
	st := dkRead(t, x)
	if len(st.Unsupported) > 0 || st.NFT == nil || len(st.NFT.Unknown)+len(st.NFT.Unlisted)+len(st.NFT.Missing) > 0 {
		t.Fatalf("Docker's tables make the host unsupported (%q) or are not known: %+v", st.Unsupported, st.NFT)
	}
	if st.NFT.GateHook != gateHook || st.NFT.Gate6 == nil {
		t.Errorf("the gate is at %+v", st.NFT.GateHook)
	}
	if got := dkPublished(st); got.Verdict != fwstate.Drop || got.Decided != "filter/FORWARD policy DROP" {
		t.Fatalf("a published port: %s by %s (%s), want UFW to drop it, which lacks the line for the mark", got.Verdict, got.Decided, got.Reason)
	}

	const list = "/usr/sbin/nft list table ip docker-bridges"
	longer := func(bytes int) string {
		text := x.answers[list].out
		rule := "\t\tip daddr 172.17.0.2 tcp dport 80 counter packets 0 bytes 0 accept\n"
		const at = "\tchain filter-forward-in__docker0 {\n"
		return strings.Replace(text, at, at+strings.Repeat(rule, (bytes-len(text))/len(rule)+1), 1)
	}
	five, nine := longer(5<<20), longer(9<<20)
	for name, tt := range map[string]struct {
		answer ldResult
		read   bool
		why    string // of a table that nft did not list; else its listing cannot be followed
	}{
		"5 MiB":            {ldResult{out: five}, true, ""},
		"9 MiB":            {ldResult{out: nine}, false, "ip docker-bridges: exec.output_too_large: /usr/sbin/nft wrote more than 8 MiB"},
		"an error of nft":  {ldResult{code: 1, stderr: "Error: No such file or directory\n"}, false, "ip docker-bridges: exited with status 1: Error: No such file or directory"},
		"a half table":     {ldResult{out: five[:len(five)/2]}, false, ""},
		"text of no table": {ldResult{out: "garbage\n"}, false, ""},
	} {
		x.answers[list] = tt.answer
		st := dkRead(t, x)
		if len(st.Unsupported) > 0 || !strings.Contains(fmt.Sprint(st.V4.Table("filter").Chain("ufw-user-input").Rules), "--dport 22") {
			t.Errorf("%s: UFW's rules are not readable beside it: %q", name, st.Unsupported)
		}
		unknown, unlisted := st.NFT.Unread()
		switch got := dkPublished(st); {
		case tt.read && (got.Verdict != fwstate.Drop || len(unknown)+len(unlisted) > 0):
			t.Errorf("%s: %s (%s), %q, %q; want it read", name, got.Verdict, got.Reason, unknown, unlisted)
		case !tt.read && (got.Verdict != fwstate.Unknown || strings.Join(unlisted, "; ") != tt.why ||
			tt.why == "" && (len(unknown) != 1 || !strings.HasPrefix(unknown[0], "ip docker-bridges: ")) || tt.why != "" && len(unknown) > 0):
			t.Errorf("%s: %s (%s), unknown %q, not listed %q; want a published port unknown and the table named", name, got.Verdict, got.Reason, unknown, unlisted)
		}
	}
}

// TestDockerNFTParts: a chain that is not there is named as missing, and a base
// chain that Darkpanel does not know, or that stands elsewhere, as unknown, but
// for one that lets everything pass.
func TestDockerNFTParts(t *testing.T) {
	text := dkRecorded(t, "ip6-docker-bridges")
	for name, tt := range map[string]struct{ was, is, unknown, missing string }{
		"as Docker writes it":  {"", "", "", ""},
		"no raw chain":         {"chain raw-PREROUTING {\n\t\ttype filter hook prerouting priority raw; policy accept;", "chain other {", "", "ip6 docker-bridges raw-PREROUTING"},
		"no chain of a bridge": {"chain nat-postrouting-in__vrouted6 {", "chain other {", "", "ip6 docker-bridges nat-postrouting-in__vrouted6"},
		"another priority":     {"hook prerouting priority raw;", "hook prerouting priority filter + 5;", "ip6 docker-bridges raw-PREROUTING", ""},
		"a new base chain":     {"\tchain nat-OUTPUT {", "\tchain in {\n\t\ttype filter hook input priority filter; policy accept;\n\t\taccept\n\t}\n\n\tchain nat-OUTPUT {", "ip6 docker-bridges in", ""},
		"a new empty one":      {"\tchain nat-OUTPUT {", "\tchain in {\n\t\ttype filter hook input priority filter; policy accept;\n\t}\n\n\tchain nat-OUTPUT {", "", ""},
	} {
		if !strings.Contains(text, tt.was) {
			t.Fatalf("%s: the recording has no %q", name, tt.was)
		}
		d := &fwstate.DockerNFT{}
		SetDocker(d, fwstate.V6, []byte(strings.Replace(text, tt.was, tt.is, 1)), nil)
		unread, unlisted := d.Unread()
		if got := strings.Join(d.Unknown, ", "); got != tt.unknown || !slices.Equal(unread, d.Unknown) || len(unlisted) > 0 {
			t.Errorf("%s: unknown is %q, unread %q, not listed %q; want %q", name, got, unread, unlisted, tt.unknown)
		}
		if got := strings.Join(d.Missing, ", "); got != tt.missing {
			t.Errorf("%s: missing is %q, want %q", name, got, tt.missing)
		}
	}
}
