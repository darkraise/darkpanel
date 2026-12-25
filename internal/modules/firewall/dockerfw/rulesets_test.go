package dockerfw

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// rsWorld is a host with containers that publish ports at every address of both
// families. A container without an IPv6 address is served by docker-proxy over IPv6.
type rsWorld struct {
	name       string
	containers []Container
	bindings   []Binding
}

func rsPorts(host, port uint16) []Published {
	return []Published{rzPub("", host, port, "tcp"), rzPub("::", host, port, "tcp")}
}

func rsWorlds() []rsWorld {
	web, api := Binding{Selector: "web", HostPort: 8080, Proto: "tcp"}, Binding{Selector: "api", HostPort: 8081, Proto: "tcp"}
	twice := Binding{Selector: "web", HostPort: 8081, Proto: "tcp"}
	both := append(rsPorts(8080, 80), rsPorts(8081, 80)...)
	one := Binding{Selector: "web", HostAddr: netip.MustParseAddr("192.0.2.10"), HostPort: 8080, Proto: "tcp"}
	service := rzContainer("web", rsPorts(8080, 80), rzEp("bridge", "docker0", "172.17.0.2", ""))
	service.Project, service.Service = "shop", "web"
	service6, service4, one6 := service, service, one
	service6.Endpoints, service4.Endpoints = []Endpoint{rzEp("bridge", "docker0", "172.17.0.2", "fd00::2")}, []Endpoint{rzEp("bridge", "docker0", "", "fd00::2")}
	one6.HostAddr = netip.MustParseAddr("2001:db8::10")
	return []rsWorld{
		{"IPv6 through docker-proxy", []Container{rzContainer("web", rsPorts(8080, 80), rzEp("bridge", "docker0", "172.17.0.2", ""))}, []Binding{web}},
		{"an address of both families", []Container{rzContainer("web", rsPorts(8080, 80), rzEp("bridge", "docker0", "172.17.0.2", "fd00::2"))}, []Binding{web}},
		{"IPv4 through docker-proxy", []Container{rzContainer("web", rsPorts(8080, 80), rzEp("bridge", "docker0", "", "fd00::2"))}, []Binding{web}},
		{"two containers with one private port", []Container{
			rzContainer("web", rsPorts(8080, 80), rzEp("bridge", "docker0", "172.17.0.2", "")),
			rzContainer("api", rsPorts(8081, 80), rzEp("bridge", "docker0", "172.17.0.3", "")),
		}, []Binding{web, api}},
		{"one private port published twice", []Container{rzContainer("web", both, rzEp("bridge", "docker0", "172.17.0.2", ""))}, []Binding{web, twice}},
		{"one private port published twice, an address of both families",
			[]Container{rzContainer("web", both, rzEp("bridge", "docker0", "172.17.0.2", "fd00::2"))}, []Binding{web, twice}},
		{"a container and its service", []Container{service}, []Binding{web, {Selector: "shop/web", HostPort: 8080, Proto: "tcp"}}},
		{"every host address and one", []Container{service}, []Binding{web, one}},
		{"one host address and every one", []Container{service}, []Binding{one, web}},
		{"a container and its service, an address of both families", []Container{service6}, []Binding{web, {Selector: "shop/web", HostPort: 8080, Proto: "tcp"}}},
		{"every host address and one of IPv6, an address of both families", []Container{service6}, []Binding{web, one6}},
		{"every host address and one, IPv4 through docker-proxy", []Container{service4}, []Binding{web, one}},
	}
}

// rsSources are the ranges of the rules: one address in a range, the range, and the
// family in one range, which is another way to say any.
var rsSources = map[fwstate.Family][]string{
	fwstate.V4: {"203.0.113.7/32", "203.0.113.0/24", "0.0.0.0/0"},
	fwstate.V6: {"2001:db8:bad::7/128", "2001:db8:bad::/48", "::/0"},
}

// rsClients are an address in both ranges, one in the wide one alone and one in neither.
var rsClients = map[fwstate.Family][]string{
	fwstate.V4: {"203.0.113.7", "203.0.113.9", "198.51.100.7"},
	fwstate.V6: {"2001:db8:bad::7", "2001:db8:bad::9", "2001:db8:1::7"},
}

// rsHost is a host on the way from one set of rules to the next.
type rsHost struct {
	w     rsWorld
	facts Facts
	rows  []ContainerRule
	cfg   fwstate.Config
	ids   int
}

func rsNew(w rsWorld) rsHost {
	empty := []byte("*filter\nCOMMIT\n")
	return rsHost{w: w, facts: rzFacts(w.containers, rzNetwork("bridge", "docker0", "172.17.0.0/16", "fd00::/64")), cfg: fwstate.Config{
		Enabled: true, IPv6: true, LogLevel: "low", DefaultInput: "DROP", DefaultOutput: "ACCEPT", DefaultForward: "DROP",
		Files: map[string]core.RestoreEntry{
			"/etc/ufw/user.rules":  {Path: "/etc/ufw/user.rules", Present: true, Data: empty},
			"/etc/ufw/user6.rules": {Path: "/etc/ufw/user6.rules", Present: true, Data: empty},
		},
	}}
}

func (h rsHost) String() string {
	var b strings.Builder
	b.WriteString(h.w.name)
	for _, r := range h.rows {
		from := "any"
		if r.From.IsValid() {
			from = r.From.String()
		}
		fmt.Fprintf(&b, "; %s :%d %s", r.Kind, r.Binding.HostPort, from)
	}
	return b.String()
}

// with is h with one more container rule, and whether Darkpanel would take it.
func (h rsHost) with(b Binding, kind Kind, from string) (rsHost, bool) {
	r := ContainerRule{ID: roULID(len(h.rows) + 1), Binding: b, Kind: kind}
	if from != "" {
		r.From = netip.MustParsePrefix(from)
	}
	if slices.ContainsFunc(h.rows, func(o ContainerRule) bool { return o.Binding == b && o.Kind == kind && o.From == r.From }) {
		return h, false
	}
	if kind == Deny && !slices.ContainsFunc(h.rows, func(o ContainerRule) bool { return o.Binding == b && o.Kind == Allow }) {
		return h, false
	}
	h.rows = append(slices.Clone(h.rows), r)
	return h, true
}

func (h rsHost) wanted(nft bool) []model.Rule {
	rules := Realize(h.rows, h.facts, DefaultSettings()).Rules
	if nft {
		rules = slices.DeleteFunc(rules, func(r model.Rule) bool { return r.Direction == model.DirRoute })
	}
	return rules
}

// rsHeld is what UFW holds, as RuleOps reads it.
func rsHeld(cfg fwstate.Config) []model.Rule {
	return slices.Concat(model.Merge(cfg.Rules4, nil), model.Merge(nil, cfg.Rules6))
}

// settle brings UFW's rules to those that the container rules need, as ufw takes each
// command, and fails unless UFW then holds each of them once, in their order.
func (h *rsHost) settle(t *testing.T, nft bool) error {
	t.Helper()
	want := h.wanted(nft)
	for i, r := range want {
		for _, o := range want[:i] {
			if roSameTuple(o, r) {
				t.Fatalf("%s: UFW keeps one of\n%+v\n%+v", h, o, r)
			}
		}
	}
	ops, err := RuleOps(rsHeld(h.cfg), want, nil, h.newID)
	if err != nil {
		return err
	}
	h.run(t, ops)
	after := rsHeld(h.cfg)
	for _, family := range []model.Family{model.FamilyV4, model.FamilyV6} {
		var labels []string
		for _, r := range want {
			if r.Family == family {
				labels = append(labels, r.Comment)
			}
		}
		if got := roLabels(after, family); !slices.Equal(got, labels) {
			t.Fatalf("%s: UFW holds the rules %q, want %q", h, got, labels)
		}
	}
	if again, err := RuleOps(after, want, nil, h.newID); err != nil || len(again) > 0 {
		t.Fatalf("%s: a second pass wants\n%s (%v)", h, roShow(again), err)
	}
	return nil
}

func (h *rsHost) newID() string { h.ids++; return roULID(1000 + h.ids) }

// run has ufw take ops.
func (h *rsHost) run(t *testing.T, ops []RuleOp) {
	t.Helper()
	have := rsHeld(h.cfg)
	for _, op := range ops {
		args := []string(nil)
		switch {
		case op.Add == nil:
			at := slices.IndexFunc(have, func(r model.Rule) bool { return r.ID == op.Delete })
			args = model.DeleteArgs(have[at])
		case op.Insert > 0:
			args = model.InsertArgs(op.Insert, *op.Add)
		default:
			args = model.AddArgs(*op.Add)
		}
		h.ufw(t, args)
	}
}

func (h *rsHost) ufw(t *testing.T, args []string) {
	t.Helper()
	next, err := predict.Edit(h.cfg, args)
	if err != nil {
		t.Fatalf("%s: ufw %q: %v", h, args, err)
	}
	h.cfg = next
}

// load is what the kernel holds of one family: Docker's and UFW's rules around the block
// or, where Docker uses nftables, the gate.
func (h rsHost) load(t *testing.T, family fwstate.Family, nft bool) *netfilter.Ruleset {
	t.Helper()
	ufw, file, input := "ufw", "/etc/ufw/user.rules", Realize(h.rows, h.facts, DefaultSettings()).Block
	if family == fwstate.V6 {
		ufw, file = "ufw6", "/etc/ufw/user6.rules"
	}
	var nat, docker strings.Builder
	for _, c := range h.facts.Containers {
		addr := c.Endpoints[0].Addr4
		if family == fwstate.V6 {
			addr = c.Endpoints[0].Addr6
		}
		if !addr.IsValid() {
			continue
		}
		for _, p := range c.Ports {
			if p.HostAddr.Is4() == addr.Is4() {
				fmt.Fprintf(&nat, "-A PREROUTING ! -i docker0 -p tcp -m tcp --dport %d -j DNAT --to-destination %s\n", p.HostPort, netip.AddrPortFrom(addr, p.ContainerPort))
				fmt.Fprintf(&docker, "-A DOCKER -d %s ! -i docker0 -o docker0 -p tcp -m tcp --dport %d -j ACCEPT\n", addr, p.ContainerPort)
			}
		}
	}
	block, first := Render(input, family), "-A FORWARD -j DOCKER-USER\n-A FORWARD -j DOCKER\n"
	if nft {
		block, first = MarkBlock(family), ""
	}
	chains, rules := []string{}, []string{}
	for _, text := range [][]byte{h.cfg.Files[file].Data, block} {
		for line := range strings.Lines(string(text)) {
			switch {
			case strings.HasPrefix(line, ":") && !slices.Contains(chains, line):
				chains = append(chains, line)
			case strings.HasPrefix(line, "-A"):
				rules = append(rules, line)
			}
		}
	}
	for _, name := range []string{ufw + "-user-input", ufw + "-user-forward", ufw + "-after-forward"} {
		if line := ":" + name + " - [0:0]\n"; !slices.Contains(chains, line) {
			chains = append(chains, line)
		}
	}
	rs, err := netfilter.ParseRestore(strings.NewReader("*nat\n:PREROUTING ACCEPT [0:0]\n" + nat.String() + "COMMIT\n" +
		"*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n:DOCKER - [0:0]\n" + strings.Join(chains, "") +
		"-A INPUT -j " + ufw + "-user-input\n" + first + "-A FORWARD -j " + ufw + "-user-forward\n-A FORWARD -j " + ufw + "-after-forward\n" +
		docker.String() + strings.Join(rules, "") + "COMMIT\n"))
	if err != nil {
		t.Fatalf("%s: %v", h, err)
	}
	if !nft {
		return rs
	}
	gate := &fwstate.DockerNFT{}
	loaded.SetGate(gate, RenderGate(input, nil, true), nil)
	return fwstate.Loaded{V4: rs, V6: rs, NFT: gate}.Evaluated(family, true)
}

// promised is what the guide says about a source outside the private ranges: it gets in
// where an allowance of the port has it and no denial of the port does, whichever of the
// bindings for it they belong to.
func (h rsHost) promised(port uint16, src netip.Addr) bool {
	in := func(kind Kind) bool {
		return slices.ContainsFunc(h.rows, func(r ContainerRule) bool {
			return r.Kind == kind && r.Binding.HostPort == port && (!r.Binding.HostAddr.IsValid() || r.Binding.HostAddr.Is4() == src.Is4()) && (!r.From.IsValid() || r.From.Contains(src))
		})
	}
	return in(Allow) && !in(Deny)
}

func rsArrives(family fwstate.Family, src netip.Addr, port uint16) fwstate.Packet {
	host := map[fwstate.Family]string{fwstate.V4: "192.0.2.10", fwstate.V6: "2001:db8::10"}[family]
	return fwstate.Packet{Family: family, Path: "input", InIface: "eth0", Src: src, Dst: netip.MustParseAddr(host),
		SrcPort: 40000, DstPort: port, Proto: "tcp", CtState: "NEW"}
}

func (h rsHost) check(t *testing.T, nft bool) {
	t.Helper()
	h.checkBut(t, nft, func(fwstate.Family, string) bool { return false })
}

// checkBut is check where another verdict is right by a rule of UFW's that but knows by
// its text.
func (h rsHost) checkBut(t *testing.T, nft bool, but func(family fwstate.Family, rule string) bool) {
	t.Helper()
	route := func(fwstate.Packet) (string, string, error) { return "forward", "docker0", nil }
	for family, clients := range rsClients {
		rs := h.load(t, family, nft)
		for _, client := range clients {
			src := netip.MustParseAddr(client)
			for _, b := range h.w.bindings {
				got := eval.Evaluate(rs, rsArrives(family, src, b.HostPort), route)
				if want := h.promised(b.HostPort, src); got.Verdict == fwstate.Unknown || (got.Verdict == fwstate.Accept) != want && !but(family, rsRule(rs, got.Decided)) {
					t.Fatalf("%s, nftables %t: %s to port %d is %s by %s (%s), want let in: %t", h, nft, src, b.HostPort, got.Verdict, got.Decided, got.Reason, want)
				}
			}
		}
	}
}

// rsRule is the text of the rule that decided names, as "filter/ufw-user-input#2".
func rsRule(rs *netfilter.Ruleset, decided string) string {
	name, number, _ := strings.Cut(strings.TrimPrefix(decided, "filter/"), "#")
	n, err := strconv.Atoi(number)
	c := rs.Table("filter").Chain(name)
	if err != nil || c == nil {
		return ""
	}
	return c.Rules[n-1].Text
}

// rsEach adds up to most container rules to w, one after the other in every order, and
// calls visit for each set, with UFW's rules as they were before the last one.
func rsEach(w rsWorld, most int, visit func(h *rsHost)) {
	var grow func(h rsHost)
	grow = func(h rsHost) {
		if len(h.rows) > 0 {
			visit(&h)
		}
		if len(h.rows) == most {
			return
		}
		for i, b := range w.bindings {
			sources := append(slices.Clone(rsSources[fwstate.V4]), rsSources[fwstate.V6]...)
			if len(w.bindings) > 1 {
				sources = []string{rsSources[fwstate.V4][0], rsSources[fwstate.V4][1], rsSources[fwstate.V6][0]}
			}
			for _, from := range append(sources, "") {
				for _, kind := range []Kind{Allow, Deny} {
					if kind == Deny && from == "" || i > 0 && len(h.rows) == 0 {
						continue
					}
					if next, ok := h.with(b, kind, from); ok {
						grow(next)
					}
				}
			}
		}
	}
	grow(rsNew(w))
}

// TestEverySmallSetOfContainerRules: whatever the rules and the order in which they came,
// UFW can hold what they need, a second pass changes nothing, and who gets in is what the
// rules say, over both families, forwarded and through docker-proxy, with Docker on
// iptables and on nftables. It stays so once a container has another address and once the
// oldest rule is gone.
func TestEverySmallSetOfContainerRules(t *testing.T) {
	for _, w := range rsWorlds() {
		for _, nft := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, nftables %t", w.name, nft), func(t *testing.T) {
				t.Parallel()
				sets := 0
				rsEach(w, 3, func(h *rsHost) {
					sets++
					if err := h.settle(t, nft); err != nil {
						t.Fatalf("%s: %v", h, err)
					}
					h.check(t, nft)

					moved := *h
					moved.facts.Containers = slices.Clone(h.facts.Containers)
					e := &moved.facts.Containers[0]
					e.Endpoints = []Endpoint{e.Endpoints[0]}
					if e.Endpoints[0].Addr4.IsValid() {
						e.Endpoints[0].Addr4 = netip.MustParseAddr("172.17.0.9")
					}
					if e.Endpoints[0].Addr6.IsValid() {
						e.Endpoints[0].Addr6 = netip.MustParseAddr("fd00::9")
					}
					if err := moved.settle(t, nft); err != nil {
						t.Fatalf("%s, with another address: %v", h, err)
					}
					moved.check(t, nft)

					fewer := *h
					fewer.rows = h.rows[1:]
					if err := fewer.settle(t, nft); err != nil {
						t.Fatalf("%s, without the oldest: %v", h, err)
					}
					fewer.check(t, nft)
				})
				t.Logf("%d sets", sets)
			})
		}
	}
}

// rsAllowCIFS is cfg after "ufw allow CIFS", an application of two protocols: two lines in
// each file, which ufw counts as one.
func rsAllowCIFS(t *testing.T, cfg fwstate.Config) fwstate.Config {
	t.Helper()
	for _, ports := range []string{"udp 137,138", "tcp 139,445"} {
		for v6, dst := range map[bool]string{false: "0.0.0.0/0", true: "::/0"} {
			tuple, err := model.ParseTuple("### tuple ### allow "+ports+" "+dst+" any "+dst+" CIFS - in", v6)
			if err != nil {
				t.Fatal(err)
			}
			if v6 {
				cfg.Rules6 = append(slices.Clone(cfg.Rules6), tuple)
			} else {
				cfg.Rules4 = append(slices.Clone(cfg.Rules4), tuple)
			}
		}
	}
	return cfg
}

// TestSmallSetsBesideARuleOfTheUser: a rule of the user's for the same traffic is named,
// whether it was there first or took the place of Darkpanel's by hand. Beside any other a
// second pass changes nothing, and somebody whom the container rules do not name gets in,
// or one whom they do does not, only by the user's rule itself.
func TestSmallSetsBesideARuleOfTheUser(t *testing.T) {
	for _, user := range []string{
		"allow in proto tcp from any to any port 8080", "deny in proto tcp from any to any port 8080",
		"allow in from any to any port 8080", "deny in from 203.0.113.0/24 to any",
		"allow in proto tcp from 2001:db8:bad::7 to any port 8080", "deny in proto tcp from 2001:db8:bad::7 to any port 8080",
		"route allow out on docker0 proto tcp from 203.0.113.7 to 172.17.0.2 port 80",
		"route deny out on docker0 proto tcp from 203.0.113.7 to 172.17.0.2 port 80",
		"route allow proto tcp from any to 172.17.0.2 port 80", "route deny proto tcp from 203.0.113.0/24 to 172.17.0.2 port 80",
		"allow CIFS",
	} {
		t.Run(user, func(t *testing.T) {
			t.Parallel()
			add := func(cfg fwstate.Config) fwstate.Config {
				if user == "allow CIFS" {
					return rsAllowCIFS(t, cfg)
				}
				next, err := predict.Edit(cfg, strings.Fields(user))
				if err != nil {
					t.Fatal(err)
				}
				return next
			}
			met := 0
			for _, w := range rsWorlds()[:2] {
				alone := rsNew(w)
				alone.cfg = add(alone.cfg)
				own := rsHeld(alone.cfg)
				for _, nft := range []bool{false, true} {
					rsEach(w, 2, func(h *rsHost) {
						first, between := *h, *h
						first.cfg, between.cfg = alone.cfg, add(h.cfg)
						if err := h.settle(t, nft); err != nil {
							t.Fatalf("%s: %v", h, err)
						}
						last := *h
						last.cfg = add(h.cfg)
						meets := slices.ContainsFunc(h.wanted(nft), func(r model.Rule) bool {
							return slices.ContainsFunc(own, func(o model.Rule) bool { return roSameTuple(o, r) })
						})
						for when, h := range map[string]rsHost{"first": first, "before the last one": between, "last": last} {
							err := h.settle(t, nft)
							taken, ok := errors.AsType[*TakenError](err)
							if ok != meets || ok && taken.Rule.Origin != model.OriginManual || !ok && err != nil {
								t.Fatalf("%s, the user's rule %s: %v, want it named: %t", h, when, err, meets)
							}
							if ok {
								met++
								continue
							}
							h.checkBut(t, nft, func(family fwstate.Family, by string) bool {
								var texts []string
								for _, c := range alone.load(t, family, nft).Table("filter").Chains {
									for _, r := range c.Rules {
										if strings.HasSuffix(c.Name, "-user-input") || strings.HasSuffix(c.Name, "-user-forward") {
											texts = append(texts, r.Text)
										}
									}
								}
								return slices.Contains(texts, by)
							})
						}
					})
				}
			}
			t.Logf("%d sets need the place of the rule", met)
		})
	}
}
