package rules

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
)

// listens adds a port that something listens on, and the container that
// publishes it.
func listens(rows ...firewall.ExposureRow) func(*fixture) {
	return func(f *fixture) {
		f.Exposure.Answer.Rows = append(f.Exposure.Answer.Rows, rows...)
		for _, r := range rows {
			if c := r.Container; c != nil && !slices.ContainsFunc(f.Facts.Docker.Containers, func(k facts.Container) bool { return k.Name == c.Name }) {
				f.Facts.Docker.Containers = append(f.Facts.Docker.Containers, facts.Container{Name: c.Name})
			}
		}
	}
}

// withoutFirewall lets every packet in that no rule names, with UFW in the
// state given: open at public addresses, inside at private ones.
func withoutFirewall(ufw, word string) func(*fixture) {
	return func(f *fixture) {
		e := f.Exposure.Answer
		e.UFW = ufw
		e.Defaults = []exposure.Default{{Family: "v4", In: word, Forward: "refused"}, {Family: "v6", In: "unreachable", Forward: "refused"}}
		for i, r := range e.Rows {
			if r.Classes[0].Stranger == "open" {
				e.Rows[i] = row(r.Proto, r.Addr, r.Port, r.Process, word, "policy")
				e.Rows[i].Container = r.Container
			}
		}
	}
}

// refusedElsewhere is a host whose filter is not UFW's: it refuses by default,
// but lets a port in at the end of its rules.
func refusedElsewhere(ufw string) func(*fixture) {
	return func(f *fixture) {
		f.Exposure.Answer.UFW = ufw
		listens(row("tcp", "0.0.0.0", 9000, "python3", "open", "policy"))(f)
	}
}

// own is a port that Darkpanel listens on and that no rule of UFW names.
func own(port uint16) func(*fixture) {
	return func(f *fixture) {
		listens(row("tcp", "0.0.0.0", port, "darkpanel", "open", "other"))(f)
		f.Facts.Listeners = append(f.Facts.Listeners, facts.Listener{Proto: "tcp", Addr: "0.0.0.0", Port: int(port), Process: "darkpanel", Own: true})
	}
}

func noExposure(f *fixture) {
	f.Exposure = Read[firewall.ExposureView]{Err: errcode.New(errcode.DeadlineExceeded, "firewall.exposure did not finish within 30s")}
}

// unsupported is a host with rules nobody can judge.
func unsupported(in string) func(*fixture) {
	return func(f *fixture) {
		f.Exposure.Answer = &firewall.ExposureView{UFW: "missing", Unsupported: []string{"ip saddr @office accept", "another"},
			Defaults: []exposure.Default{{Family: "v4", In: in, Forward: in}, {Family: "v6", In: in, Forward: in}}}
	}
}

// sshWaits is a host where systemd holds SSH's port until the first
// connection, and whose filter is not UFW's.
func sshWaits(f *fixture) {
	f.Exposure.Answer.Rows[0] = row("tcp", "0.0.0.0", 22, "systemd", "open", "other")
}

func dockerSilent(f *fixture) {
	f.Exposure.Answer.DockerUnavailable = "Docker did not answer in time"
}

// dockerFrozen is a host whose Docker does not answer, while its proxy, or it
// itself where that is turned off, goes on holding the ports of its containers.
func dockerFrozen(holder string) func(*fixture) {
	return func(f *fixture) {
		dockerSilent(f)
		dockerLate(f)
		for i := range f.Exposure.Answer.Rows {
			if r := &f.Exposure.Answer.Rows[i]; r.Container != nil {
				r.Container, r.Process = nil, holder
				f.Facts.Listeners = append(f.Facts.Listeners, facts.Listener{Proto: r.Proto, Addr: r.Addr, Port: int(r.Port), Process: holder})
			}
		}
	}
}

const (
	unexplained  = "The host could not read this."
	unreadRules  = "The firewall of this host has rules Darkpanel cannot read: ip saddr @office accept."
	unreadDocker = "The ports that containers publish could not be read: Docker did not answer in time."
)

// pastUFW are the cases of a port that Docker opens past UFW, and of what a
// container's port looks like when Docker does not say whose it is. inside is
// true for a check that also judges a host without any firewall.
func pastUFW(check string, port uint16, severity, title string, inside bool) []testCase {
	object := fmt.Sprintf("port:tcp/%d", port)
	opens := func(ufw string) func(*fixture) {
		refuses := func(f *fixture) { f.Exposure.Answer.UFW = ufw } // another filter does
		if inside {
			refuses = withoutFirewall(ufw, "open")
		}
		return both(refuses, listens(published("0.0.0.0", port, 1234, "box", "open", "docker")))
	}
	of := func(name, cause, who, reason string, change func(*fixture)) testCase {
		return testCase{check: check, name: name, change: change, outcome: finding, reason: reason, found: []result{{severity: severity, cause: cause, object: object,
			title: strings.Replace(title, "WHO", strings.TrimPrefix(who, "process "), 1), value: who, read: "address 0.0.0.0; " + who + "; let in by Docker's rules"}}}
	}
	cases := []testCase{
		of("Docker opened it, and UFW is off", "docker_off", "container box", "", opens("off")),
		of("Docker opened it, and UFW is missing", "docker_missing", "container box", "", opens("missing")),
		of("Docker opened it, and UFW is not loaded", "docker_not_loaded", "container box", "", opens("not loaded")),
		of("Docker answers, and has no proxy", "docker", "container box", "", func(f *fixture) {
			r := published("0.0.0.0", port, 1234, "box", "open", "docker")
			r.Process = "dockerd"
			listens(r)(f)
		}),
		of("a swarm publishes it", "swarm", "process dockerd", "", listens(row("tcp", "0.0.0.0", port, "dockerd", "open", "docker"))),
		of("Docker does not say whose it is", "docker", "process docker-proxy", unreadDocker, both(listens(published("0.0.0.0", port, 1234, "box", "open", "docker")), dockerFrozen("docker-proxy"))),
		of("Docker holds it itself, and does not say for whom", "docker", "process dockerd", unreadDocker, both(listens(published("0.0.0.0", port, 1234, "box", "open", "docker")), dockerFrozen("dockerd"))),
		of("nothing else is known of its container", "docker", "container box", late, both(listens(published("0.0.0.0", port, 1234, "box", "open", "docker")), dockerLate)),
		of("its container started a moment ago", "docker", "container box", unexplained, func(f *fixture) {
			f.Exposure.Answer.Rows = append(f.Exposure.Answer.Rows, published("0.0.0.0", port, 1234, "box", "open", "docker"))
		}),
	}
	if inside {
		cases = append(cases, of("Docker opened it, and UFW lets in by default", "docker_open_by_default", "container box", "", opens("on")),
			of("Docker opened it, and UFW lets in over IPv6", "docker_open_by_default", "container box", "",
				both(listens(published("0.0.0.0", port, 1234, "box", "open", "docker")), func(f *fixture) { f.Exposure.Answer.Defaults[1].In = "open" })))
	}
	return cases
}

var portCases = slices.Concat(pastUFW("ports.no-login-service", 6379, critical, "Redis (6379/tcp) is open to everybody", true),
	pastUFW("ports.internal-service", 3306, high, "MySQL (3306/tcp) is open to everybody", true),
	pastUFW("ports.unplanned", 8080, high, "8080/tcp (WHO) is open without a rule", false), []testCase{
		{check: "firewall.off", name: "UFW refuses", outcome: pass, read: "ufw on; incoming IPv4 refused; incoming IPv6 unreachable"},
		{check: "firewall.off", name: "UFW is off", change: withoutFirewall("off", "open"), outcome: finding,
			found: []result{{severity: medium, cause: "off", title: "No firewall closes this host's ports", value: "off",
				read: "ufw off; incoming IPv4 open; incoming IPv6 unreachable; open ports 22/tcp, 68/udp, 80/tcp, 8443/tcp"}}},
		{check: "firewall.off", name: "UFW is missing, and Redis is open", change: both(listens(row("tcp", "0.0.0.0", 6379, "redis-server", "open", "policy")), withoutFirewall("missing", "open")), outcome: finding,
			found: []result{{severity: high, cause: "missing", title: "No firewall closes this host's ports", value: "off"}}},
		{check: "firewall.off", name: "UFW is off, and systemd's resolver answers neighbours", change: both(listens(row("udp", "0.0.0.0", 5355, "systemd-resolve", "open", "policy")), withoutFirewall("off", "open")), outcome: finding,
			found: []result{{severity: medium, cause: "off", title: "No firewall closes this host's ports", value: "off"}}},
		{check: "firewall.off", name: "UFW is off, and another program is at the resolver's port", change: both(listens(row("udp", "0.0.0.0", 5355, "python3", "open", "policy")), withoutFirewall("off", "open")), outcome: finding,
			found: []result{{severity: high, cause: "off", title: "No firewall closes this host's ports", value: "off"}}},
		{check: "firewall.off", name: "the rules are not loaded", change: withoutFirewall("not loaded", "open"), outcome: finding,
			found: []result{{severity: medium, cause: "not_loaded", title: "UFW is turned on, but its rules are not loaded", value: "not loaded"}}},
		{check: "firewall.off", name: "open by default over IPv6", change: func(f *fixture) { f.Exposure.Answer.Defaults[1].In = "open" }, outcome: finding,
			found: []result{{severity: medium, cause: "open_by_default", title: "The firewall lets in what no rule names", value: "open by default"}}},
		{check: "firewall.off", name: "a private host", change: both(listens(row("tcp", "0.0.0.0", 6379, "redis-server", "open", "policy")), withoutFirewall("off", "inside")), outcome: finding,
			found: []result{{severity: medium, cause: "off", title: "No firewall closes this host's ports", value: "off",
				read: "ufw off; incoming IPv4 inside; incoming IPv6 unreachable; ports within reach 22/tcp, 68/udp, 80/tcp, 6379/tcp, 8443/tcp"}}},
		{check: "firewall.off", name: "SSH's port is known by its program", change: both(func(f *fixture) { f.Exposure.Answer.Rows[0] = row("tcp", "0.0.0.0", 2222, "sshd, systemd", "open", "") },
			withoutFirewall("off", "open"), sshLate), outcome: finding, found: []result{{severity: medium, cause: "off", title: "No firewall closes this host's ports", value: "off"}}},
		{check: "firewall.off", name: "nobody can judge a port", change: both(withoutFirewall("off", "open"), listens(row("tcp", "0.0.0.0", 9000, "python3", "unknown", ""))), outcome: finding,
			found: []result{{severity: high, cause: "off", title: "No firewall closes this host's ports", value: "off",
				read: "ufw off; incoming IPv4 open; incoming IPv6 unreachable; open ports 22/tcp, 68/udp, 80/tcp, 8443/tcp; whether more ports are open could not be read"}}},
		{check: "firewall.off", name: "nobody knows which port is Darkpanel's", change: both(withoutFirewall("off", "open"), func(f *fixture) { f.fail(facts.PartListeners, facts.ReasonLate) }), outcome: finding,
			found: []result{{severity: high, cause: "off", title: "No firewall closes this host's ports", value: "off",
				read: "ufw off; incoming IPv4 open; incoming IPv6 unreachable; open ports 22/tcp, 68/udp, 80/tcp, 8443/tcp; which open ports are SSH's or Darkpanel's could not be read"}}},
		{check: "firewall.off", name: "Docker's ports are not listed", change: both(withoutFirewall("off", "open"), dockerSilent), outcome: finding,
			found: []result{{severity: high, cause: "off", title: "No firewall closes this host's ports", value: "off",
				read: "ufw off; incoming IPv4 open; incoming IPv6 unreachable; open ports 22/tcp, 68/udp, 80/tcp, 8443/tcp; whether more ports are open could not be read"}}},
		{check: "firewall.off", name: "rules nobody can read that accept", change: unsupported("unknown"), outcome: unsure, reason: unreadRules},
		{check: "firewall.off", name: "rules nobody can read that refuse", change: unsupported("refused"), outcome: pass, read: "ufw missing; incoming IPv4 refused; incoming IPv6 refused"},
		{check: "firewall.off", name: "late", change: noExposure, outcome: unsure, reason: late},
		{check: "firewall.off", name: "IPv4 is refused, and nobody knows of IPv6", change: func(f *fixture) { f.Exposure.Answer.Defaults[1].In = "unknown" }, outcome: unsure,
			reason: "The firewall of this host has a rule Darkpanel cannot judge."},
		{check: "firewall.off", name: "IPv4 is open, and nobody knows of IPv6", change: both(withoutFirewall("off", "open"), func(f *fixture) { f.Exposure.Answer.Defaults[1].In = "unknown" }), outcome: finding,
			found: []result{{severity: medium, cause: "off", title: "No firewall closes this host's ports", value: "off"}}},
		{check: "firewall.off", name: "without the firewall module", change: func(f *fixture) {
			f.Exposure, f.Facts.Exposure = Read[firewall.ExposureView]{Err: errcode.New(errcode.ModuleUnavailable, "module firewall is unavailable on host h1: disabled")}, f.Exposure.Answer
		}, outcome: pass, read: "ufw on; incoming IPv4 refused; incoming IPv6 unreachable"},

		{check: "ports.no-login-service", name: "none listens", outcome: pass, read: "none of 8 ports is open"},
		{check: "ports.no-login-service", name: "Redis in a container", change: both(runs(facts.Container{Name: "shop-redis-1", Project: "shop", Service: "redis"}),
			listens(published("0.0.0.0", 6379, 6379, "shop-redis-1", "open", "docker"))), outcome: finding, found: []result{{severity: critical, cause: "docker", object: "port:tcp/6379", title: "Redis (6379/tcp) is open to everybody", value: "container shop/redis",
			read: "address 0.0.0.0; container shop/redis; let in by Docker's rules"}}},
		{check: "ports.no-login-service", name: "a rule of UFW on a private host", change: listens(row("udp", "0.0.0.0", 11211, "memcached", "inside", "ufw")), outcome: finding,
			found: []result{{severity: high, cause: "ufw", object: "port:udp/11211", title: "Memcached (11211/udp) is open to everyone who can reach this host", value: "process memcached"}}},
		{check: "ports.no-login-service", name: "Darkpanel opened it", change: listens(published("0.0.0.0", 9200, 9200, "search", "open", "darkpanel")), outcome: finding,
			found: []result{{severity: critical, cause: "darkpanel", object: "port:tcp/9200", title: "Elasticsearch (9200/tcp) is open to everybody", value: "container search"}}},
		{check: "ports.no-login-service", name: "another program opened it", change: listens(row("tcp", "::", 27017, "mongod", "open", "other")), outcome: finding,
			found: []result{{severity: critical, cause: "other", object: "port:tcp/27017", title: "MongoDB (27017/tcp) is open to everybody", value: "process mongod",
				read: "address ::; process mongod; let in by a rule of another program"}}},
		{check: "ports.no-login-service", name: "UFW is off", change: both(listens(row("tcp", "0.0.0.0", 2379, "etcd", "open", "policy")), withoutFirewall("off", "open")), outcome: finding,
			found: []result{{severity: critical, cause: "off", object: "port:tcp/2379", title: "etcd (2379/tcp) is open to everybody", value: "process etcd"}}},
		{check: "ports.no-login-service", name: "UFW is missing", change: both(listens(row("tcp", "0.0.0.0", 4369, "epmd", "open", "policy")), withoutFirewall("missing", "open")), outcome: finding,
			found: []result{{severity: critical, cause: "missing", object: "port:tcp/4369", title: "epmd (4369/tcp) is open to everybody", value: "process epmd"}}},
		{check: "ports.no-login-service", name: "UFW is not loaded", change: both(listens(row("tcp", "0.0.0.0", 5984, "beam.smp", "open", "policy")), withoutFirewall("not loaded", "open")), outcome: finding,
			found: []result{{severity: critical, cause: "not_loaded", object: "port:tcp/5984", title: "CouchDB (5984/tcp) is open to everybody", value: "process beam.smp"}}},
		{check: "ports.no-login-service", name: "UFW lets in by default", change: both(listens(row("tcp", "0.0.0.0", 11211, "memcached", "open", "policy")), withoutFirewall("on", "open")), outcome: finding,
			found: []result{{severity: critical, cause: "open_by_default", object: "port:tcp/11211", title: "Memcached (11211/tcp) is open to everybody", value: "process memcached"}}},
		{check: "ports.no-login-service", name: "limited", change: listens(row("tcp", "0.0.0.0", 6379, "redis-server", "refused", "")), outcome: pass, read: "none of 8 ports is open; 6379/tcp limited"},
		{check: "ports.no-login-service", name: "a rule nobody can judge", change: listens(row("tcp", "0.0.0.0", 6379, "redis-server", "unknown", "")), outcome: unsure,
			reason: "The firewall of this host has a rule Darkpanel cannot judge."},

		{check: "ports.internal-service", name: "limited", outcome: pass, read: "none of 23 ports is open; 5432/tcp limited"},
		{check: "ports.internal-service", name: "of each kind", change: listens(row("tcp", "0.0.0.0", 3306, "mariadbd", "open", "ufw"), row("tcp", "0.0.0.0", 445, "smbd", "inside", "ufw"),
			row("udp", "0.0.0.0", 53, "named", "open", "ufw"), row("tcp", "0.0.0.0", 21, "vsftpd", "inside", "ufw")), outcome: finding, found: []result{
			{severity: high, cause: "ufw", object: "port:tcp/3306", title: "MySQL (3306/tcp) is open to everybody", value: "process mariadbd"},
			{severity: medium, cause: "ufw", object: "port:tcp/445", title: "File sharing (445/tcp) is open to everyone who can reach this host", value: "process smbd"},
			{severity: medium, cause: "ufw", object: "port:udp/53", title: "DNS (53/udp) is open to everybody", value: "process named"},
			{severity: low, cause: "ufw", object: "port:tcp/21", title: "FTP (21/tcp) is open to everyone who can reach this host", value: "process vsftpd"},
		}},
		{check: "ports.internal-service", name: "a container that Darkpanel opened", change: listens(published("0.0.0.0", 3306, 3306, "db", "open", "darkpanel")), outcome: finding,
			found: []result{{severity: high, cause: "darkpanel", object: "port:tcp/3306", title: "MySQL (3306/tcp) is open to everybody", value: "container db"}}},
		{check: "ports.internal-service", name: "a container past the firewall", change: listens(published("0.0.0.0", 3306, 3306, "db", "open", "policy")), outcome: finding,
			found: []result{{severity: high, cause: "docker", object: "port:tcp/3306", title: "MySQL (3306/tcp) is open to everybody", value: "container db", read: "address 0.0.0.0; container db; let in by the default policy"}}},
		{check: "ports.internal-service", name: "UFW's own rules", change: listens(row("udp", "0.0.0.0", 5353, "avahi-daemon", "open", "ufw-framework")), outcome: finding,
			found: []result{{severity: medium, cause: "other", object: "port:udp/5353", title: "mDNS (5353/udp) is open to everybody", value: "process avahi-daemon", read: "address 0.0.0.0; process avahi-daemon; let in by UFW's own rules"}}},
		{check: "ports.internal-service", name: "UFW is off", change: both(listens(row("tcp", "0.0.0.0", 631, "cupsd", "open", "policy")), withoutFirewall("off", "open")), outcome: finding,
			found: []result{{severity: high, cause: "off", object: "port:tcp/631", title: "Printing (631/tcp) is open to everybody", value: "process cupsd"}}},
		{check: "ports.internal-service", name: "UFW is missing", change: both(listens(row("tcp", "0.0.0.0", 389, "slapd", "open", "policy")), withoutFirewall("missing", "open")), outcome: finding,
			found: []result{{severity: high, cause: "missing", object: "port:tcp/389", title: "LDAP (389/tcp) is open to everybody", value: "process slapd"}}},
		{check: "ports.internal-service", name: "UFW is not loaded", change: both(listens(row("udp", "0.0.0.0", 161, "snmpd", "open", "policy")), withoutFirewall("not loaded", "open")), outcome: finding,
			found: []result{{severity: high, cause: "not_loaded", object: "port:udp/161", title: "SNMP (161/udp) is open to everybody", value: "process snmpd"}}},
		{check: "ports.internal-service", name: "UFW lets in by default", change: both(listens(row("tcp", "0.0.0.0", 873, "systemd, rsync", "open", "policy")), withoutFirewall("on", "open")), outcome: finding,
			found: []result{{severity: medium, cause: "open_by_default", object: "port:tcp/873", title: "rsync (873/tcp) is open to everybody", value: "process systemd"}}},
		{check: "ports.internal-service", name: "one is open and one unknown", change: listens(row("tcp", "0.0.0.0", 5900, "vnc", "open", "ufw"), row("tcp", "0.0.0.0", 3389, "xrdp", "unknown", "")), outcome: finding,
			reason: "The firewall of this host has a rule Darkpanel cannot judge.",
			found:  []result{{severity: high, cause: "ufw", object: "port:tcp/5900", title: "Remote desktop (5900/tcp) is open to everybody", value: "process vnc"}}},
		{check: "ports.internal-service", name: "late", change: noExposure, outcome: unsure, reason: late},

		{check: "ports.unplanned", name: "every one has a rule", outcome: pass, read: "open by a rule: 22/tcp, 68/udp, 80/tcp, 8443/tcp"},
		{check: "ports.unplanned", name: "those that another check judges, and the web's", change: both(warned("0.0.0.0:2375"), listens(published("0.0.0.0", 443, 443, "shop-web-1", "open", "docker"),
			published("0.0.0.0", 6379, 6379, "cache", "open", "docker"), row("tcp", "0.0.0.0", 2375, "dockerd", "open", "other"), row("udp", "0.0.0.0", 40000, "named", "unknown", ""))), outcome: pass,
			read: "open by a rule: 22/tcp, 68/udp, 80/tcp, 8443/tcp; everyday ports: 443/tcp open, 40000/udp unknown; judged by other checks: 2375/tcp open, 6379/tcp open"},
		{check: "ports.unplanned", name: "Darkpanel's own", change: own(8444), outcome: pass, read: "open by a rule: 22/tcp, 68/udp, 80/tcp, 8443/tcp; everyday ports: 8444/tcp open"},
		{check: "ports.unplanned", name: "another program shares Darkpanel's port", change: both(own(8444), func(f *fixture) {
			f.Facts.Listeners = append(f.Facts.Listeners, facts.Listener{Proto: "tcp", Addr: "10.0.0.5", Port: 8444, Process: "nc"})
		}), outcome: finding, found: []result{{severity: high, cause: "other", object: "port:tcp/8444", title: "8444/tcp (darkpanel) is open without a rule", value: "process darkpanel"}}},
		{check: "ports.unplanned", name: "a container shares Darkpanel's port", change: both(own(8444), func(f *fixture) {
			f.Exposure.Answer.Rows[len(f.Exposure.Answer.Rows)-1] = published("0.0.0.0", 8444, 80, "shop-web-1", "open", "docker")
		}), outcome: finding, found: []result{{severity: high, cause: "docker", object: "port:tcp/8444", title: "8444/tcp (container shop/web) is open without a rule", value: "container shop/web"}}},
		{check: "ports.unplanned", name: "none is open", change: func(f *fixture) { f.Exposure.Answer.Rows = nil }, outcome: pass, read: "no port is open"},
		{check: "ports.unplanned", name: "Docker opened it", change: both(listens(published("0.0.0.0", 8080, 80, "shop-web-1", "open", "docker"))), outcome: finding,
			found: []result{{severity: high, cause: "docker", object: "port:tcp/8080", title: "8080/tcp (container shop/web) is open without a rule", value: "container shop/web"}}},
		{check: "ports.unplanned", name: "by the default policy of a private host", change: listens(row("tcp", "0.0.0.0", 9000, "python3", "inside", "policy")), outcome: finding,
			found: []result{{severity: medium, cause: "open_by_default", object: "port:tcp/9000", title: "9000/tcp (python3) is open without a rule", value: "process python3"}}},
		{check: "ports.unplanned", name: "UFW is off, and another filter refuses", change: refusedElsewhere("off"), outcome: finding,
			found: []result{{severity: high, cause: "off", object: "port:tcp/9000", title: "9000/tcp (python3) is open without a rule", value: "process python3"}}},
		{check: "ports.unplanned", name: "UFW is missing, and another filter refuses", change: refusedElsewhere("missing"), outcome: finding,
			found: []result{{severity: high, cause: "missing", object: "port:tcp/9000", title: "9000/tcp (python3) is open without a rule", value: "process python3"}}},
		{check: "ports.unplanned", name: "UFW is not loaded, and another filter refuses", change: refusedElsewhere("not loaded"), outcome: finding,
			found: []result{{severity: high, cause: "not_loaded", object: "port:tcp/9000", title: "9000/tcp (python3) is open without a rule", value: "process python3"}}},
		{check: "ports.unplanned", name: "by a rule of another program", change: listens(row("udp", "0.0.0.0", 5000, "", "open", "other")), outcome: finding,
			found: []result{{severity: high, cause: "other", object: "port:udp/5000", title: "5000/udp is open without a rule", value: "no program named"}}},
		{check: "ports.unplanned", name: "a random port is named by its program", change: listens(row("tcp", "0.0.0.0", 41237, "rpc.statd", "open", "other"), row("tcp", "::", 41239, "rpc.statd", "open", "other"),
			row("udp", "0.0.0.0", 41237, "rpc.statd", "open", "other")), outcome: finding,
			found: []result{{severity: high, cause: "other", object: "port:tcp/rpc.statd", title: "41237/tcp (rpc.statd) is open without a rule", value: "process rpc.statd"}}},
		{check: "ports.unplanned", name: "it has a rule", change: listens(row("tcp", "0.0.0.0", 9000, "python3", "open", "ufw"), row("tcp", "0.0.0.0", 9001, "derper", "open", "tailscale"), row("tcp", "0.0.0.0", 9002, "x", "refused", "")),
			outcome: pass, read: "open by a rule: 22/tcp, 68/udp, 80/tcp, 8443/tcp, 9000/tcp, 9001/tcp"},
		{check: "ports.unplanned", name: "no firewall at all", change: both(listens(row("tcp", "0.0.0.0", 9000, "python3", "open", "policy")), withoutFirewall("off", "open")), outcome: spared,
			reason: "No firewall closes this host's ports; that finding lists the open ones."},
		{check: "ports.unplanned", name: "rules nobody can read", change: unsupported("refused"), outcome: unsure, reason: unreadRules},
		{check: "ports.unplanned", name: "nobody knows which are Darkpanel's", change: both(listens(row("tcp", "0.0.0.0", 9000, "darkpanel", "open", "other")), func(f *fixture) { f.fail(facts.PartListeners, facts.ReasonLate) }),
			outcome: unsure, reason: late},
		{check: "ports.unplanned", name: "UFW is off for IPv6 alone", change: both(listens(row("tcp", "::", 9000, "python3", "open", "policy")), func(f *fixture) { f.Exposure.Answer.Defaults[1].In = "open" }), outcome: spared,
			reason: "The firewall lets in what no rule names; that finding lists the open ones."},
		{check: "ports.unplanned", name: "nobody knows this word for UFW", change: both(func(f *fixture) { f.Exposure.Answer.UFW = "x" }, listens(published("0.0.0.0", 8080, 80, "box", "open", "docker"))), outcome: finding,
			found: []result{{severity: high, cause: "docker", object: "port:tcp/8080", title: "8080/tcp (container box) is open without a rule", value: "container box"}}},
		{check: "ports.unplanned", name: "a random port of a container, and another", change: both(runs(facts.Container{Name: "shop-app-1", Project: "shop", Service: "app"}),
			listens(published("0.0.0.0", 40000, 80, "shop-app-1", "open", "docker"), published("0.0.0.0", 8080, 81, "shop-app-1", "open", "docker"))), outcome: finding, found: []result{
			{severity: high, cause: "docker", object: "port:tcp/8080", title: "8080/tcp (container shop/app) is open without a rule", value: "container shop/app"},
			{severity: high, cause: "docker", object: "port:tcp/container shop/app", title: "40000/tcp (container shop/app) is open without a rule", value: "container shop/app"},
		}},
		{check: "ports.unplanned", name: "a random port of a container that nobody knew of", change: both(listens(published("0.0.0.0", 40000, 80, "shop-app-1", "open", "docker")), dockerLate), outcome: finding, reason: late,
			found: []result{{severity: high, cause: "docker", object: "port:tcp/container shop-app-1", title: "40000/tcp (container shop-app-1) is open without a rule", value: "container shop-app-1"}}},
		{check: "ports.unplanned", name: "systemd waits for SSH, and a filter that is not UFW's lets it in", change: sshWaits, outcome: pass,
			read: "open by a rule: 68/udp, 80/tcp, 8443/tcp; everyday ports: 22/tcp open"},
		{check: "ports.unplanned", name: "it could be SSH's", change: both(sshWaits, sshLate), outcome: unsure, reason: late},
		{check: "ports.unplanned", name: "SSH has no UDP port", change: both(listens(row("udp", "0.0.0.0", 5000, "systemd", "open", "other")), sshLate), outcome: finding,
			found: []result{{severity: high, cause: "other", object: "port:udp/5000", title: "5000/udp (systemd) is open without a rule", value: "process systemd"}}},
		{check: "ports.unplanned", name: "SSH's ports are known, though not all else of it", change: both(listens(row("tcp", "0.0.0.0", 9090, "systemd", "open", "other")), func(f *fixture) { f.partly(facts.PartSSH, "x") }), outcome: finding,
			found: []result{{severity: high, cause: "other", object: "port:tcp/9090", title: "9090/tcp (systemd) is open without a rule", value: "process systemd"}}},
		{check: "ports.unplanned", name: "it could be Docker's API", change: both(listens(row("tcp", "0.0.0.0", 2375, "dockerd", "open", "other")), dockerLate), outcome: unsure, reason: late},
		{check: "ports.unplanned", name: "an address without an answer for strangers", change: func(f *fixture) {
			listens(row("tcp", "0.0.0.0", 9000, "python3", "", ""))(f)
			f.Exposure.Answer.Rows[len(f.Exposure.Answer.Rows)-1].Classes = []exposure.Verdict{{Class: "localhost", Verdict: "open"}}
		}, outcome: unsure, reason: unexplained},
	})

// When nobody knows how far a stranger gets to a port, no check of a port has
// passed.
func TestUnjudgedPortsAreUnknown(t *testing.T) {
	checks := []string{"ports.no-login-service", "ports.internal-service", "ports.unplanned"}
	for name, c := range map[string]struct {
		change func(*fixture)
		reason string
	}{
		"unsupported rules":          {unsupported("refused"), unreadRules},
		"the exposure failed":        {noExposure, late},
		"both reads of it failed":    {both(noExposure, func(f *fixture) { f.fail(facts.PartExposure, "no interfaces") }), "The host could not read this: no interfaces."},
		"Docker's ports not listed":  {dockerSilent, unreadDocker},
		"and nobody knows of Docker": {both(dockerSilent, func(f *fixture) { f.fail(facts.PartDocker, facts.ReasonLate) }), unreadDocker},
		"an agent without the answer": {func(f *fixture) {
			f.Exposure = Read[firewall.ExposureView]{Err: errcode.New(errcode.ActionUnknown, "x")}
		}, oldAgent},
	} {
		f := healthy(t)
		c.change(f)
		for _, id := range checks {
			if got := f.outcome(t, id); got.Outcome != unsure || got.Reason != c.reason {
				t.Errorf("%s: %s is %s, %q; want unknown, %q", name, id, got.Outcome, got.Reason, c.reason)
			}
		}
	}
	// On a host without Docker's socket no port is missing.
	f := healthy(t)
	dockerSilent(f)
	f.Facts.Docker = &facts.Docker{}
	for _, id := range checks {
		if got := f.outcome(t, id); got.Outcome != pass {
			t.Errorf("without Docker: %s is %s, %q", id, got.Outcome, got.Reason)
		}
	}
	// A port that is known to be open is a finding all the same, and the check
	// says that there may be more.
	f = healthy(t)
	both(dockerSilent, listens(row("tcp", "0.0.0.0", 6379, "redis-server", "open", "ufw")))(f)
	if got := f.outcome(t, "ports.no-login-service"); got.Outcome != finding || got.Reason != unreadDocker || len(got.Findings) != 1 {
		t.Errorf("Redis is open and Docker silent: %+v", got)
	}
}

// Behind a router the findings about ports are one step milder and say who can
// reach the host. What is bound to an address the internet does not reach is
// no finding.
func TestInside(t *testing.T) {
	step := map[string]string{critical: high, high: medium, medium: low}
	for _, s := range slices.Concat(noLogin, internal) {
		id := "ports.no-login-service"
		if !slices.Contains(noLogin, s) {
			id = "ports.internal-service"
		}
		for stranger, want := range map[string]struct{ severity, whom string }{
			"open": {s.severity, "everybody"}, "inside": {step[s.severity], "everyone who can reach this host"},
		} {
			f := healthy(t)
			listens(row(s.proto, "0.0.0.0", uint16(s.number), "x", stranger, "ufw"))(f) //nolint:gosec // G115: a port of the rules fits
			got := f.outcome(t, id).Findings
			if len(got) != 1 || got[0].Severity != want.severity || !strings.HasSuffix(got[0].Data.Title, " is open to "+want.whom) {
				t.Errorf("%s %d/%s, %s: %+v, want %s, %q", s.name, s.number, s.proto, stranger, got, want.severity, want.whom)
			}
		}
	}
	f := healthy(t)
	for _, addr := range []string{"10.0.0.5", "172.17.0.1", "192.168.122.1", "127.0.0.1", "fd00::5"} {
		listens(row("tcp", addr, 6379, "redis-server", "unreachable", ""), row("tcp", addr, 5432, "postgres", "unreachable", ""), row("tcp", addr, 9000, "python3", "unreachable", ""))(f)
	}
	for _, id := range []string{"ports.no-login-service", "ports.internal-service", "ports.unplanned"} {
		if got := f.outcome(t, id); got.Outcome != pass {
			t.Errorf("%s: %s, %+v; want passed for ports bound to private addresses", id, got.Outcome, got.Findings)
		}
	}
	// One address of the port that is open counts, whatever the others are.
	listens(row("tcp", "0.0.0.0", 6379, "redis-server", "refused", ""), row("tcp", "::", 6379, "redis-server", "open", "ufw"))(f)
	if got := f.outcome(t, "ports.no-login-service"); len(got.Findings) != 1 || got.Findings[0].Data.Read != "address ::; process redis-server; let in by a rule of UFW" {
		t.Errorf("open over IPv6 alone: %+v", got)
	}
}

// Without a firewall each open port is a finding of one check, and the finding
// about the firewall lists them all without changing with them.
func TestOnePortOneCheck(t *testing.T) {
	f := healthy(t)
	f.Facts.Listeners = append(f.Facts.Listeners, facts.Listener{Proto: "tcp", Addr: "0.0.0.0", Port: 2375, Process: "dockerd"})
	f.Facts.Docker.Warned = []string{"0.0.0.0:2375"}
	listens(row("tcp", "0.0.0.0", 6379, "redis-server", "open", "policy"), row("tcp", "0.0.0.0", 2375, "dockerd", "open", "policy"), row("tcp", "0.0.0.0", 5432, "postgres", "open", "policy"),
		row("tcp", "0.0.0.0", 9000, "python3", "open", "policy"))(f)
	about := func(f *fixture) map[string][]string {
		out := map[string][]string{}
		for _, o := range f.judge().Outcomes {
			for _, g := range o.Findings {
				if strings.HasPrefix(g.Object, "port:") {
					out[g.Object] = append(out[g.Object], o.ID)
				}
			}
		}
		return out
	}
	// UFW refuses by default here, and somebody's rule lets these in.
	for i := range f.Exposure.Answer.Rows {
		if r := &f.Exposure.Answer.Rows[i]; r.Classes[0].Origin == "policy" {
			r.Classes[0].Origin = "other"
		}
	}
	want := map[string]string{"port:tcp/6379": "ports.no-login-service", "port:tcp/2375": "docker.api-tcp", "port:tcp/5432": "ports.internal-service", "port:tcp/9000": "ports.unplanned"}
	got := about(f)
	for object, id := range want {
		if !slices.Equal(got[object], []string{id}) {
			t.Errorf("%s is a finding of %q, want %s alone", object, got[object], id)
		}
	}
	if len(got) != len(want) {
		t.Errorf("findings about %v, want %v", got, want)
	}

	withoutFirewall("off", "open")(f)
	delete(want, "port:tcp/9000") // the finding about the firewall lists it
	got = about(f)
	for object, id := range want {
		if !slices.Equal(got[object], []string{id}) {
			t.Errorf("no firewall: %s is a finding of %q, want %s alone", object, got[object], id)
		}
	}
	if len(got) != len(want) {
		t.Errorf("no firewall: findings about %v, want %v", got, want)
	}
	before := f.outcome(t, "firewall.off").Findings[0]
	if want := "open ports 22/tcp, 68/udp, 80/tcp, 2375/tcp, 5432/tcp, 6379/tcp, 8443/tcp, 9000/tcp"; !strings.HasSuffix(before.Data.Read, want) {
		t.Errorf("read %q, want it to end with %q", before.Data.Read, want)
	}
	f.Exposure.Answer.Rows = f.Exposure.Answer.Rows[:len(f.Exposure.Answer.Rows)-1]
	if after := f.outcome(t, "firewall.off").Findings[0]; after.Fingerprint != before.Fingerprint || after.Data.Value != before.Data.Value || after.Data.Read == before.Data.Read {
		t.Errorf("one port closed: %+v after %+v; want another list and the same value", after, before)
	}

	// A list that is too long says how much of it is missing.
	for port := range uint16(30) {
		listens(row("tcp", "0.0.0.0", 9000+port, "python3", "open", "policy"))(f)
	}
	if all := f.outcome(t, "firewall.off").Findings[0].Data.Read; !strings.HasSuffix(all, ", 9013/tcp, 9014/tcp and 15 more") {
		t.Errorf("37 open ports: read %q", all)
	}
	for port := range uint16(30) {
		listens(row("tcp", "10.0.0.5", 8000+port, "python3", "inside", "policy"))(f)
	}
	if all := f.outcome(t, "firewall.off").Findings[0].Data.Read; !strings.Contains(all, ", 9001/tcp, 9002/tcp and 27 more; ports within reach 8000/tcp, ") || !strings.HasSuffix(all, ", 8008/tcp and 21 more") {
		t.Errorf("37 open ports, and 30 within reach: read %q", all)
	}
	dockerSilent(f)
	if all := f.outcome(t, "firewall.off").Findings[0].Data.Read; !strings.Contains(all, " more; ports within reach ") || !strings.HasSuffix(all, " more; whether more ports are open could not be read") {
		t.Errorf("37 open ports, 30 within reach, and Docker silent: read %q", all)
	}
}
