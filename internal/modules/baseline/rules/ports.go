package rules

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

// What to do when no rule keeps strangers out, by what UFW is like.
var (
	ufwOff  = remedy{cause: "off", page: "firewall", scope: operate, text: "Press **Add rule** for SSH first, then **Enable**."}
	ufwOpen = remedy{cause: "open_by_default", page: "firewall", scope: operate,
		text: "Under **Default policy for** choose incoming, under **Policy** deny. Then press **Set default policy**."}
	ufwNotLoaded = remedy{cause: "not_loaded", scope: admin,
		text: "Load the rules again. Often nftables.service clears them at its start: then turn it off.",
		commands: []command{
			{label: "Load the rules", line: "sudo ufw reload"},
			{label: "Turn nftables.service off", line: "sudo systemctl disable nftables"},
		}}
	ufwMissing = remedy{cause: "missing", page: "system/packages", scope: operate,
		text: "Search for ufw and press **Install**. Then, on the page Firewall, add a rule for SSH first and turn the firewall on."}
)

// gated is what comes of Darkpanel's Docker integration. With iptables Docker opens
// ports past UFW, so that UFW alone closes none of them. With nftables UFW closes
// them all, and leaves containers without connections. The integration works only
// while UFW is on and refuses by default.
const gated = ": then a published port stays closed until Allow on the container's page opens it."

// The remedies of an open port, by what lets strangers in: a rule that
// somebody made for it, or anything else. Those of a port that Docker opens go
// by what UFW is like, too.
var (
	ruled = []remedy{
		{cause: "ufw", page: "firewall", scope: operate,
			text: "**Delete** the rule. Or press **Add rule** for the addresses that need the port, and delete the wide rule."},
		{cause: "darkpanel", page: "docker", scope: operate,
			text: "In Compose publish it as {publish}. Or take back what Allow on the container's page opened, with darkpanel firewall container remove; darkpanel firewall docker get lists the ids.",
			commands: []command{
				{label: "List what is allowed", line: "sudo darkpanel firewall docker get --local"},
				{label: "Take back the one with this ID", line: "sudo darkpanel firewall container remove --local --confirm --id ID"},
			}},
	}
	unruled = []remedy{
		{cause: "docker", page: "firewall", scope: operate, text: "In Compose publish it as {publish}. Or press **Enable integration**" + gated},
		{cause: "docker_" + ufwOff.cause, page: "firewall", scope: operate,
			text: "In Compose publish it as {publish}. Or turn the firewall on: press **Add rule** for SSH first, then **Enable**. That alone closes it only where Docker uses nftables, and cuts containers off there, so press **Enable integration** too" + gated},
		{cause: "docker_" + ufwNotLoaded.cause, scope: admin,
			text: "In Compose publish it as {publish}. Or load UFW's rules again and press Enable integration on the page Firewall" + gated +
				" Often nftables.service clears the rules at its start: then turn it off.",
			commands: ufwNotLoaded.commands},
		{cause: "docker_" + ufwMissing.cause, page: "system/packages", scope: operate,
			text: "In Compose publish it as {publish}. Or search for ufw and press **Install**. Then, on the page Firewall, add a rule for SSH first, turn the firewall on and press Enable integration" + gated},
		{cause: "swarm", scope: admin,
			text:     "A Docker swarm publishes this port, on every address. Take it out of the published ports of its service: other services reach it without that.",
			commands: []command{{label: "List the services with their ports", line: "sudo docker service ls"}}},
		{cause: "other", scope: admin, text: "A rule made by hand or by another program lets it in. The commands list the rules.",
			commands: []command{
				{label: "List the rules of iptables", line: "sudo iptables -S"},
				{label: "List the rules of nftables", line: "sudo nft list ruleset"},
			}},
		ufwOff, ufwOpen, ufwNotLoaded, ufwMissing,
	}
	closing = slices.Concat(ruled, unruled, []remedy{
		{cause: "docker_" + ufwOpen.cause, page: "firewall", scope: operate,
			text: "In Compose publish it as {publish}. Or choose incoming under **Default policy for** and deny under **Policy**, press **Set default policy** and after that **Enable integration**" + gated},
	})
)

var portChecks = []Check{
	{
		ID: "firewall.off", Title: "Firewall", Group: "Firewall and ports", Since: 1,
		Expected: "Incoming connections are refused unless a rule allows them",
		Why:      "Every service that listens is open to everybody, also one that somebody installs tomorrow.",
		judge:    (*host).firewallOff,
		remedies: []remedy{ufwOff, ufwOpen, ufwNotLoaded, ufwMissing},
	},
	{
		ID: "ports.no-login-service", Title: "Services that often have no login", Group: "Firewall and ports", Since: 1,
		Expected: "Bound to 127.0.0.1 or a private network",
		Why:      "Programs search the internet for this port and steal or delete what they find. It often runs without a login.",
		judge:    func(h *host) verdict { return h.services(noLogin) },
		remedies: closing,
	},
	{
		ID: "ports.internal-service", Title: "Internal services open to everybody", Group: "Firewall and ports", Since: 1,
		Expected: "Open to the hosts that need it",
		Why:      "Such services are made for private networks. Passwords are guessed and holes are tried here first.",
		judge:    func(h *host) verdict { return h.services(internal) },
		remedies: closing,
	},
	{
		ID: "ports.unplanned", Title: "Open ports without a rule", Group: "Firewall and ports", Since: 1,
		Expected: "Each open port has a rule",
		Why:      "Docker can open published ports past the firewall, so this port may be open by accident.",
		judge:    (*host).unplanned,
		remedies: unruled,
	},
}

// firewallCause is which of the firewall's remedies fits the host.
func (h *host) firewallCause() string {
	switch h.view.UFW {
	case "missing":
		return ufwMissing.cause
	case "off":
		return ufwOff.cause
	case "not loaded":
		return ufwNotLoaded.cause
	}
	return ufwOpen.cause
}

// byDefault is how far a stranger gets with a packet that no rule names, to a
// port of the host and through it.
func (h *host) byDefault(family string) (in, forward string) {
	for _, d := range h.view.Defaults {
		if d.Family == family {
			return d.In, d.Forward
		}
	}
	return reachUnknown, reachUnknown
}

// lets reports whether a word of the exposure's defaults says that a stranger
// gets in.
func lets(word string) bool { return word == reachOpen || word == reachInside }

func (h *host) firewallOff() verdict {
	if h.view == nil {
		return unknown(h.blind)
	}
	in4, _ := h.byDefault("v4")
	in6, _ := h.byDefault("v6")
	looked := []string{"ufw " + h.view.UFW, "incoming IPv4 " + in4, "incoming IPv6 " + in6}
	switch {
	case lets(in4) || lets(in6):
	case in4 == reachUnknown || in6 == reachUnknown:
		if h.blind != "" {
			return unknown(h.blind)
		}
		return unknown(unjudged(""))
	default:
		return passed(looked...)
	}
	var doubts []string
	if h.unlisted() != "" {
		doubts = append(doubts, "whether more ports are open could not be read")
	}
	open, within := false, map[string][]string{}
	for _, p := range h.ports {
		within[p.reach] = append(within[p.reach], p.String())
		everyday, why := h.everyday(p)
		switch {
		case everyday:
		case p.reach == reachUnknown:
			doubts = append(doubts, "whether more ports are open could not be read")
		case p.reach == reachOpen && why != "":
			doubts = append(doubts, "which open ports are SSH's or Darkpanel's could not be read")
		case p.reach == reachOpen:
			open = true
		}
	}
	f := Finding{Severity: report.SeverityMedium}
	switch {
	case open:
		f.Severity = report.SeverityHigh
	case doubts != nil:
		f.Severity, f.Sure = report.SeverityHigh, report.SeverityMedium
	}
	f.Data = Data{Title: "No firewall closes this host's ports", Value: "off", Cause: h.firewallCause(),
		Read: readLists(looked, []long{{"open ports ", within[reachOpen]}, {"ports within reach ", within[reachInside]}}, sorted(doubts)...)}
	switch f.Data.Cause {
	case ufwNotLoaded.cause:
		f.Data.Title, f.Data.Value = "UFW is turned on, but its rules are not loaded", "not loaded"
	case ufwOpen.cause:
		f.Data.Title, f.Data.Value = "The firewall lets in what no rule names", "open by default"
	}
	return found(f)
}

// service is a service that is not made for the internet, by its port.
type service struct {
	number   int
	proto    string
	name     string
	severity string
}

var noLogin = []service{
	{6379, "tcp", "Redis", report.SeverityCritical},
	{11211, "tcp", "Memcached", report.SeverityCritical},
	{11211, "udp", "Memcached", report.SeverityCritical},
	{27017, "tcp", "MongoDB", report.SeverityCritical},
	{9200, "tcp", "Elasticsearch", report.SeverityCritical},
	{5984, "tcp", "CouchDB", report.SeverityCritical},
	{4369, "tcp", "epmd", report.SeverityCritical},
	{2379, "tcp", "etcd", report.SeverityCritical},
}

var internal = []service{
	{3306, "tcp", "MySQL", report.SeverityHigh},
	{5432, "tcp", "PostgreSQL", report.SeverityHigh},
	{1433, "tcp", "SQL Server", report.SeverityHigh},
	{1434, "udp", "SQL Server", report.SeverityHigh},
	{445, "tcp", "File sharing", report.SeverityHigh},
	{139, "tcp", "File sharing", report.SeverityHigh},
	{137, "udp", "File sharing", report.SeverityHigh},
	{3389, "tcp", "Remote desktop", report.SeverityHigh},
	{5900, "tcp", "Remote desktop", report.SeverityHigh},
	{389, "tcp", "LDAP", report.SeverityHigh},
	{161, "udp", "SNMP", report.SeverityHigh},
	{631, "tcp", "Printing", report.SeverityHigh},
	{21, "tcp", "FTP", report.SeverityMedium},
	{23, "tcp", "Telnet", report.SeverityMedium},
	{69, "udp", "TFTP", report.SeverityMedium},
	{873, "tcp", "rsync", report.SeverityMedium},
	{111, "tcp", "RPC", report.SeverityMedium},
	{111, "udp", "RPC", report.SeverityMedium},
	{53, "udp", "DNS", report.SeverityMedium},
	{123, "udp", "Time service", report.SeverityMedium},
	{5353, "udp", "mDNS", report.SeverityMedium},
	{1883, "tcp", "MQTT", report.SeverityMedium},
	{5672, "tcp", "AMQP", report.SeverityMedium},
}

// known reports whether a port is that of a service in noLogin or internal.
func (p port) known() bool {
	at := func(s service) bool { return s.number == p.number && s.proto == p.proto }
	return slices.ContainsFunc(noLogin, at) || slices.ContainsFunc(internal, at)
}

// milder is the severity of what only those get at who are near the host.
func milder(severity string) string {
	switch severity {
	case report.SeverityCritical:
		return report.SeverityHigh
	case report.SeverityHigh:
		return report.SeverityMedium
	}
	return report.SeverityLow
}

func (h *host) services(list []service) verdict {
	var v verdict
	looked := []string{fmt.Sprintf("none of %d ports is open", len(list))}
	for _, s := range list {
		reach, why := h.reach(s.proto, s.number)
		number := fmt.Sprintf("%d/%s", s.number, s.proto)
		severity, whom := s.severity, "everybody"
		switch reach {
		case reachUnknown:
			v.missing.add(why, "port:"+s.proto+"/"+strconv.Itoa(s.number))
			continue
		case reachLimited:
			looked = append(looked, number+" "+reachLimited)
			continue
		case reachNone:
			continue
		case reachInside:
			severity, whom = milder(severity), "everyone who can reach this host"
		}
		p := h.ports[slices.IndexFunc(h.ports, func(p port) bool { return p.number == s.number && p.proto == s.proto })]
		h.letIn(&v, p, severity, s.name+" ("+number+") is open to "+whom)
	}
	v.read = read(looked...)
	return v
}

// letIn adds the finding about a port that lets strangers in.
func (h *host) letIn(v *verdict, p port, severity, text string) {
	who, doubt := h.listener(p)
	object := p.object(who)
	if doubt != "" {
		v.missing.add(doubt, object)
	}
	d := Data{Title: text, Value: who, Args: args{"publish": {p.published()}}, Cause: "other"}
	by := "a rule of another program"
	switch p.origin {
	case "ufw":
		d.Cause, by = "ufw", "a rule of UFW"
	case "ufw-framework":
		by = "UFW's own rules"
	case "darkpanel":
		d.Cause, by = "darkpanel", "Darkpanel's rule for the container"
	case "docker":
		d.Cause, by = h.dockerCause(p), "Docker's rules"
	case "tailscale":
		by = "Tailscale's rules"
	case "policy":
		d.Cause, by = h.firewallCause(), "the default policy"
		if p.row.Container != nil {
			d.Cause = h.dockerCause(p) // the policy for the packets that go through the host, not for those to it
		}
	}
	d.Read = read("address "+p.row.Addr, who, "let in by "+by)
	v.found = append(v.found, Finding{Object: object, Severity: severity, Data: d, guess: doubt != ""})
}

// dockerCause is which of the remedies of a port that Docker opens fits the
// host.
func (h *host) dockerCause(p port) string {
	in4, _ := h.byDefault("v4")
	in6, _ := h.byDefault("v6")
	cause := h.firewallCause()
	switch {
	case p.row.Container == nil && p.heldBy("dockerd") && h.view.DockerUnavailable == "":
		return "swarm" // dockerd holds the port of a container only where there is one
	case cause == ufwOpen.cause && !lets(in4) && !lets(in6):
		return "docker" // UFW is on and refuses by default
	}
	return "docker_" + cause
}

// published is how Compose publishes a port for this host alone. Which port it
// is inside a container that nobody could name is for the reader to say.
func (p port) published() string {
	inside, udp := "PORT", ""
	if p.proto == "udp" {
		udp = "/udp"
	}
	if c := p.row.Container; c != nil {
		inside = strconv.Itoa(int(c.ContainerPort))
	} else {
		udp += ", with the container's own port as PORT"
	}
	return fmt.Sprintf("127.0.0.1:%d:%s%s", p.number, inside, udp)
}

// object names a port, one that a program takes at random by the program.
func (p port) object(who string) string {
	if p.number >= firstRandom && who != nobody {
		return "port:" + p.proto + "/" + strings.TrimPrefix(who, "process ")
	}
	return "port:" + p.proto + "/" + strconv.Itoa(p.number)
}

const nobody = "no program named"

// listener is who listens on a port, by names that stay the same when a
// container or a program starts anew. doubt is why it may be somebody else.
func (h *host) listener(p port) (who, doubt string) {
	if c := p.row.Container; c != nil {
		name, known := h.containerNamed(c.Name)
		if !known {
			doubt = cmp.Or(h.gap(facts.PartDocker).why, unread(""))
		}
		return "container " + name, doubt
	}
	if p.heldBy("docker-proxy") || p.heldBy("dockerd") {
		doubt = h.unlisted() // the port of a container that Docker did not name
	}
	if names := processes(p.row.Process); names[0] != "" {
		return "process " + strings.Join(names, ", "), doubt
	}
	return nobody, doubt
}

func (h *host) unplanned() verdict {
	if h.blind != "" {
		return unknown(h.blind)
	}
	if off := h.firewallOff().found; off != nil {
		return skipped(off[0].Data.Title + "; that finding lists the open ones.")
	}
	var v verdict
	var ruled, everyday, elsewhere []string
	docker := h.gap(facts.PartDocker)
	for _, p := range h.ports {
		who, doubt := h.listener(p)
		object := p.object(who)
		v.missing.look(object)
		severity, text := report.SeverityHigh, title("%s is open without a rule", p.String())
		if p.reach == reachInside {
			severity = report.SeverityMedium
		}
		if who != nobody {
			text = title("%s (%s) is open without a rule", p.String(), strings.TrimPrefix(who, "process "))
		}
		containers := "port:" + p.proto + "/container "
		fine, why := h.everyday(p)
		switch {
		case p.reach == reachLimited:
		case p.reach != reachUnknown && !slices.Contains([]string{"policy", "docker", "other"}, p.origin):
			ruled = append(ruled, p.String())
		case fine:
			everyday = append(everyday, p.String()+" "+p.reach)
		case p.known() || h.dockerAnswers(p):
			elsewhere = append(elsewhere, p.String()+" "+p.reach)
		case p.reach == reachUnknown:
			v.missing.add(p.why, object)
		case why != "":
			v.missing.add(why, object)
		case docker.all && p.origin != "docker" && p.row.Container == nil && p.proto == "tcp" && p.heldBy("dockerd"):
			v.missing.add(docker.why, object) // it could be Docker's API, which another check judges
		case doubt != "" && p.number >= firstRandom && h.knew("ports.unplanned", containers):
			v.missing.add(doubt, containers) // it could be that one, under another name
		default:
			h.letIn(&v, p, severity, text)
		}
	}
	if why := h.unlisted(); why != "" {
		v.missing.add(why, "port:")
	}
	v.read = cmp.Or(readLists(nil, []long{{"open by a rule: ", ruled}, {"everyday ports: ", everyday}, {"judged by other checks: ", elsewhere}}), "no port is open")
	return v
}

// knew reports whether an earlier check of that id found an object that begins
// so.
func (h *host) knew(check, start string) bool {
	return slices.ContainsFunc(h.rows.Findings, func(k Known) bool { return k.Check == check && strings.HasPrefix(k.Object, start) })
}
