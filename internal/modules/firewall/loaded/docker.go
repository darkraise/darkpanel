package loaded

import (
	"bytes"
	"context"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// The nftables tables beside those of iptables that the firewall reads.
var (
	dockerTable4 = nftTable{Family: "ip", Name: fwstate.DockerTable}
	dockerTable6 = nftTable{Family: "ip6", Name: fwstate.DockerTable}
	gateTable    = nftTable{Family: "inet", Name: fwstate.GateTable}
)

// overlayTable is the name of what Docker adds for a swarm, in the family ip or
// ip6. Its rules touch nothing but the packets between the swarm's hosts.
const overlayTable = "docker-overlay"

type dockerChain struct {
	name string
	hook netfilter.NFTHook
}

// dockerBase are the base chains of Docker's table and where they stand.
var dockerBase = []dockerChain{
	{"raw-PREROUTING", netfilter.NFTHook{Type: "filter", Hook: "prerouting", Priority: -300}},
	{"nat-PREROUTING", netfilter.NFTHook{Type: "nat", Hook: "prerouting", Priority: -100}},
	{"nat-OUTPUT", netfilter.NFTHook{Type: "nat", Hook: "output", Priority: -100}},
	{"filter-FORWARD", netfilter.NFTHook{Type: "filter", Hook: "forward"}},
	{"nat-POSTROUTING", netfilter.NFTHook{Type: "nat", Hook: "postrouting", Priority: 100}},
}

// dockerBridge starts the names of the chains that Docker makes for a bridge;
// the bridge follows.
var dockerBridge = []string{"filter-forward-in__", "filter-forward-out__", "nat-postrouting-in__", "nat-postrouting-out__"}

// gateHook is where Darkpanel's table has its only base chain, "gate".
var gateHook = netfilter.NFTHook{Type: "filter", Hook: "forward", Priority: -10}

// SetDocker puts one of Docker's tables into d, from what nft lists of it. The
// table counts as unread when err says why it was not listed, or when the
// listing cannot be followed. A base chain that Darkpanel does not know, or that
// stands somewhere else than Docker puts it, is replaced as
// fwstate.UnknownChain says, unless it lets everything pass.
func SetDocker(d *fwstate.DockerNFT, f fwstate.Family, listed []byte, err error) {
	name, into := dockerTable4, &d.Docker4
	if f == fwstate.V6 {
		name, into = dockerTable6, &d.Docker6
	}
	full := name.Family + " " + name.Name
	var t *netfilter.Table
	var hooks map[string]netfilter.NFTHook
	why := &d.Unlisted
	if err == nil {
		why = &d.Unknown
		t, hooks, err = netfilter.ParseNFT(bytes.NewReader(listed), f == fwstate.V6)
	}
	if err != nil {
		text := err.Error()
		// The command behind the error names the table again.
		if _, rest, ok := strings.Cut(text, full); ok {
			text = strings.TrimLeft(rest, ": ")
		}
		*why = append(*why, full+": "+text)
		*into = &netfilter.Table{Name: name.Name, Incompatible: "not read: " + text}
		return
	}
	*into = t

	var bridges []string
	for _, c := range t.Chains {
		if _, bridge, ok := strings.Cut(c.Name, "__"); ok && !slices.Contains(bridges, bridge) {
			bridges = append(bridges, bridge)
		}
	}
	missing := func(chain string) {
		if t.Chain(chain) == nil {
			d.Missing = append(d.Missing, full+" "+chain)
		}
	}
	for _, b := range dockerBase {
		missing(b.name)
	}
	for _, bridge := range bridges {
		for _, prefix := range dockerBridge {
			missing(prefix + bridge)
		}
	}

	chains := t.Chains
	t.Chains = nil
	for _, c := range chains {
		hook, base := hooks[c.Name]
		switch {
		case !base || slices.Contains(dockerBase, dockerChain{c.Name, hook}):
			t.Chains = append(t.Chains, c)
		case len(c.Rules) > 0 || c.Policy != "ACCEPT":
			d.Unknown = append(d.Unknown, full+" "+c.Name)
			stand := fwstate.UnknownChain + strings.ToUpper(hook.Hook)
			if t.Chain(stand) == nil {
				t.Chains = append(t.Chains, netfilter.Chain{Name: stand, Builtin: true, Policy: "ACCEPT"})
			}
			in := t.Chain(stand)
			in.Rules = append(in.Rules, netfilter.Rule{Text: c.Name, Unsupported: []string{"nft base chain " + c.Name}})
		}
	}
}

// DockerTables reads Docker's two tables alone, as Reader.Read does beside all
// others. One that nft does not list is in them as unread. It is for a host whose
// Docker keeps its rules there: on another one the question could make the
// kernel load a module.
func DockerTables(ctx context.Context, x core.Runner) (*fwstate.DockerNFT, error) {
	d := &fwstate.DockerNFT{}
	for _, t := range []struct {
		family fwstate.Family
		table  nftTable
	}{{fwstate.V4, dockerTable4}, {fwstate.V6, dockerTable6}} {
		out, err := run(ctx, x, "/usr/sbin/nft", "list", "table", t.table.Family, t.table.Name)
		if err != nil && ctx.Err() != nil {
			return nil, err
		}
		SetDocker(d, t.family, out, err)
	}
	return d, nil
}

// SetGate puts Darkpanel's own table into d, from what nft lists of it or from
// the text of its file. It counts as unread like one of Docker's, and also when
// its base chain is not where Darkpanel puts it.
func SetGate(d *fwstate.DockerNFT, text []byte, err error) {
	for _, f := range []struct {
		v6   bool
		into **netfilter.Table
	}{{false, &d.Gate4}, {true, &d.Gate6}} {
		t := &netfilter.Table{Name: fwstate.GateTable}
		var hooks map[string]netfilter.NFTHook
		failed := err
		if failed == nil {
			var read *netfilter.Table
			if read, hooks, failed = netfilter.ParseNFT(bytes.NewReader(text), f.v6); failed == nil {
				t = read
			}
		}
		d.GateHook = hooks["gate"]
		switch {
		case failed != nil:
			t.Incompatible = "not read: " + failed.Error()
		case len(hooks) != 1 || d.GateHook != gateHook:
			t.Incompatible = "its base chain is not the one that Darkpanel writes"
		}
		*f.into = t
	}
}
