package controller_test

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/controller"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// refuse is a host that refuses the changes with one of these names.
func refuse(code errcode.Code, detail string, changes ...string) func(string) error {
	return func(what string) error {
		if slices.Contains(changes, what) {
			return errcode.New(code, detail)
		}
		return nil
	}
}

func TestNewHostFirst(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	e.run("host.add", mesh.HostAddInput{Network: "office", HostID: "web-3"})
	got := e.pass()
	if want := []string{"web-3 rules", "web-3 apply"}; len(got) != 4 || !slices.Equal(got[:2], want) {
		t.Errorf("the pass changed %q, want %q first", got, want)
	}
	e.knows("web-1", "web-2", "web-3")
	e.knows("web-2", "web-1", "web-3")
	e.knows("web-3", "web-1", "web-2")
	e.changed("a pass later", e.pass())
	if n := e.office().Network; n.State != "ok" || n.Connected != 3 {
		t.Errorf("the network is %+v", n)
	}
}

func TestKeyCutOff(t *testing.T) {
	e := newEnv(t)
	e.create("web-1", "web-2")
	back := e.sessions["web-1"]
	delete(e.sessions, "web-1")
	e.pass()
	key := e.held("web-2").key
	// The controller stopped before it stored the new key.
	e.sql(`UPDATE wireguard_members SET public_key = NULL, key_since = 0, confirmed = '', observed = '', observed_at = 0`)
	e.sessions["web-1"] = back
	got := e.pass()
	if e.held("web-2").key != key || e.member("web-2").PublicKey != key {
		t.Errorf("web-2 has another key after the restart; the pass changed %q", got)
	}
	e.knows("web-1", "web-2")
	e.knows("web-2", "web-1")
}

func TestCutFirst(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2", "web-3")
	e.run("device.add", phone("web-1", "web-2"))
	e.pass()
	key := e.device("phone").PublicKey
	first := func(got []string, want ...string) {
		t.Helper()
		if len(got) < len(want) || !slices.Equal(slices.Sorted(slices.Values(got[:len(want)])), want) {
			t.Errorf("the pass changed %q, want %q first", got, want)
		}
		for _, host := range []string{"web-1", "web-2"} {
			if slices.Contains(e.peersOf(host), key) {
				t.Errorf("%s still lets the phone in", host)
			}
		}
	}
	// Every host is behind, and web-2 takes nothing whole.
	e.hosts["web-2"].refuses = refuse(errcode.WireGuardPortInUse, "51820/udp is in use by dnsmasq", "web-2 apply")
	e.run("network.update", mesh.NetworkUpdateInput{Network: "office", MTU: 1300})
	e.run("device.remove", mesh.DeviceRemoveInput{Network: "office", Name: "phone"})
	first(e.pass(), "web-1 apply", "web-2 cut")
	if m := e.member("web-2"); m.State != "refused" || m.Detail != "51820/udp is in use by dnsmasq" || m.RetryAt == nil {
		t.Errorf("web-2 is %+v", m)
	}

	// It waits after that refusal, and has the phone again.
	h := e.held("web-2")
	h.Peers = append(h.Peers, mesh.InterfacePeer{PublicKey: key, Address: netip.MustParseAddr("10.83.7.129")})
	first(e.pass(), "web-2 cut")
	e.knows("web-2", "web-1", "web-3")

	// A host that is removed goes in the same way.
	gone := e.held("web-3").key
	e.run("network.update", mesh.NetworkUpdateInput{Network: "office", MTU: 1310})
	e.run("host.remove", mesh.HostRemoveInput{Network: "office", HostID: "web-3"})
	if got := e.pass(); len(got) < 2 || !slices.Equal(slices.Sorted(slices.Values(got[:2])), []string{"web-1 apply", "web-2 cut"}) {
		t.Errorf("without web-3 the pass changed %q", got)
	}
	for _, host := range []string{"web-1", "web-2"} {
		if slices.Contains(e.peersOf(host), gone) {
			t.Errorf("%s still lets web-3 in", host)
		}
	}
}

// TestRepairKeepsWordsForAdmins: why a host's change needs repair can quote a
// program, and then only the code of its cause says so.
func TestRepairKeepsWordsForAdmins(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	e.hosts["web-1"].repair = &core.ChangeError{Code: string(errcode.NeedsRepair), Cause: string(errcode.ServicesRefused), Message: "systemd refused: hunter2"}
	e.run("network.update", mesh.NetworkUpdateInput{Network: "office", MTU: 1300})
	e.pass()
	if m := e.member("web-1"); m.State != "refused" || m.Detail != errcode.ServicesRefused.Title() || strings.Contains(e.log.String(), "hunter2") {
		t.Errorf("web-1 is %+v, and the log says %s", m, &e.log)
	}
}

func TestHostDecides(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	id := e.held("web-1").Network
	for what, change := range map[string]func(*machine){
		"without a record":           func(m *machine) { delete(m.networks, id) },
		"with the state of a backup": func(m *machine) { m.networks[id].Revision = "older" },
		"with a changed interface":   func(m *machine) { m.networks[id].state = mesh.InterfaceDifferent },
		"without its interface":      func(m *machine) { m.networks[id].state = mesh.InterfaceMissing },
		"without its boot unit":      func(m *machine) { m.networks[id].noUnit = true },
	} {
		e.clock.Advance(25 * time.Hour)
		e.changed("as wanted", e.pass())
		change(e.hosts["web-1"])
		if got := e.pass(); !slices.Contains(got, "web-1 apply") {
			t.Errorf("a host %s is not told; the pass changed %q", what, got)
		}
		e.pass()
		if m := e.member("web-1"); m.State != "current" || m.Peers[0].State != "connected" {
			t.Errorf("a host that was %s is %+v", what, m)
		}
	}
}

func TestStaleAddress(t *testing.T) {
	e := newEnv(t)
	in := office("web-1", "web-2")
	in.Hosts[1].Endpoint = "none" // only it can begin a session
	e.run("network.create", in)
	e.pass()
	e.changed("as wanted", e.pass())
	lost := map[string]netip.AddrPort{e.held("web-1").key: netip.MustParseAddrPort("198.51.100.9:51820")}
	e.held("web-2").at = lost
	back := e.sessions["web-1"]
	delete(e.sessions, "web-1")
	e.changed("while the other host is offline", e.pass())
	e.sessions["web-1"] = back
	e.changed("while web-2 looks for web-1 where it was", e.pass(), "web-2 apply")
	e.changed("found again", e.pass())
	if m := e.member("web-2"); m.State != "current" || m.Peers[0].State != "connected" {
		t.Errorf("web-2 is %+v", m)
	}
	// Whatever makes it look elsewhere again gets an hour.
	e.held("web-2").at = lost
	e.changed("lost once more", e.pass())
	e.clock.Advance(time.Hour)
	e.changed("an hour later", e.pass(), "web-2 apply")
}

func TestKeyRefused(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2", "web-3")
	first := e.held("web-2").key

	e.held("web-2").key = e.held("web-1").key // the disk of web-1 was copied onto web-2
	e.changed("with the key of another host", e.pass(), "web-2 apply", "web-1 apply", "web-3 apply")
	second := e.held("web-2").key
	if second == first || second == e.held("web-1").key || e.member("web-2").PublicKey != second {
		t.Errorf("web-2 goes on with a key that it must not use")
	}
	e.knows("web-3", "web-1", "web-2")

	e.clock.Advance(25 * time.Hour)
	e.pass()
	e.held("web-2").key = first // and now it was put back to its state from before
	e.changed("with a key it had before", e.pass(), "web-2 apply", "web-1 apply", "web-3 apply")
	if third := e.held("web-2").key; third == first || third == second || e.member("web-2").PublicKey != third {
		t.Error("web-2 goes on with a key it had before")
	}
	e.knows("web-3", "web-1", "web-2")
	const want = "web-2 to be replaced: this is a key of web-1\nweb-2 to be replaced: the host had this key before"
	if got := e.notes(); got != want {
		t.Errorf("the audit log says\n%s\nwant\n%s", got, want)
	}

	// The key of a device and a former one of another host are no better.
	e.run("device.add", phone("web-1"))
	for _, key := range []string{e.device("phone").PublicKey, first} {
		e.clock.Advance(25 * time.Hour)
		e.pass()
		e.held("web-3").key = key
		e.pass()
		if e.held("web-3").key == key || e.member("web-3").PublicKey == key {
			t.Error("web-3 goes on with a key that it must not use")
		}
	}
	if got := strings.TrimPrefix(e.notes(), want); got != "\nweb-3 to be replaced: this is a key of phone\nweb-3 to be replaced: this is a key of web-2" {
		t.Errorf("then the audit log says %s", got)
	}

	// One that goes on with it has failed, and is told less and less often.
	e.clock.Advance(25 * time.Hour)
	e.pass()
	tries := 0
	for range 5 * 60 {
		e.held("web-2").key = first
		if slices.Contains(e.pass(), "web-2 apply") {
			tries++
		}
		e.clock.Advance(50 * time.Second)
	}
	if tries != 3 {
		t.Errorf("in 5 hours web-2 was told %d times to replace the key", tries)
	}
}

// TestEnrolledDuringPass: a host that was revoked is enrolled again while the
// service tells the others something. Nobody gets the key that it had, which
// may be on a disk that was stolen.
func TestEnrolledDuringPass(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2", "web-3")
	e.run("device.add", phone("web-3"))
	e.pass()
	stolen, from := e.held("web-1").key, e.revoke("web-1")
	e.pass()
	e.clock.Advance(time.Hour)
	e.run("device.remove", mesh.DeviceRemoveInput{Network: "office", Name: "phone"})
	e.hosts["web-3"].refuses = func(string) error { // it alone has somebody to let go of
		if e.sessions["web-1"] == (netip.Addr{}) {
			e.enroll("web-1", from)
		}
		return nil
	}
	e.pass()
	for _, host := range []string{"web-2", "web-3"} {
		if slices.Contains(e.peersOf(host), stolen) {
			t.Errorf("%s lets the old key of web-1 in", host)
		}
	}
	laptop := phone("web-1")
	laptop.Name = "laptop"
	_, err := e.plan("device.add", laptop)
	e.refused(err, errcode.WireGuardNotReady, "/hosts/0 web-1 has not set the network up yet")
	e.pass()
	if e.held("web-1").key == stolen {
		t.Error("web-1 keeps its old key")
	}
	e.knows("web-2", "web-1", "web-3")
}

// TestKeyNobodyTook: the key that a host used before it was revoked may be
// stolen as well when nobody had taken it over yet.
func TestKeyNobodyTook(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	e.clock.Advance(time.Hour)
	other := controller.Key("nobody asked for it")
	e.held("web-1").key = other
	e.changed("with a key that nobody asked for", e.pass())
	from := e.revoke("web-1")
	e.pass()
	e.clock.Advance(time.Hour)
	e.enroll("web-1", from)
	fresh := func(what string) {
		t.Helper()
		e.changed(what, e.pass(), "web-1 apply", "web-2 apply")
		if e.held("web-1").key == other {
			t.Errorf("%s: web-1 goes on with the key from before", what)
		}
		e.knows("web-2", "web-1")
	}
	fresh("enrolled again")
	e.clock.Advance(25 * time.Hour)
	e.pass()
	e.held("web-1").key = other
	fresh("put back to its disk from before")

	// Neither is the key that it has kept since it was in the network the last time.
	other = e.held("web-1").key
	from = e.revoke("web-1")
	e.run("host.remove", mesh.HostRemoveInput{Network: "office", HostID: "web-1"})
	e.pass()
	e.clock.Advance(time.Hour)
	e.enroll("web-1", from)
	e.run("host.add", mesh.HostAddInput{Network: "office", HostID: "web-1"})
	e.pass()
	if e.held("web-1").key == other {
		t.Error("web-1 is back in the network with the key from before")
	}
	e.knows("web-2", "web-1")
}

// TestTwoLiars: hosts that say again and again that they use a key which they
// must not use do not keep the others busy, also when there are two of them.
func TestTwoLiars(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2", "web-3")
	lie := map[string]string{"web-1": e.held("web-2").key, "web-2": e.held("web-1").key}
	told := map[string]int{}
	for range 120 {
		for host, key := range lie {
			e.held(host).key = key
		}
		for _, what := range e.passNow() {
			told[what]++
		}
		e.clock.Advance(time.Minute)
	}
	if told["web-3 apply"] > 4 || told["web-1 apply"] > 4 || told["web-2 apply"] > 4 {
		t.Errorf("in two hours the hosts were changed %v", told)
	}
	if got := strings.Count(e.notes(), "\n"); got > 6 {
		t.Errorf("the audit log has %d keys", got+1)
	}
	if m := e.member("web-1"); m.State != "key" || m.RetryAt == nil {
		t.Errorf("web-1 is %+v", m)
	}
	// Whoever repaired it does not wait.
	delete(lie, "web-1")
	e.run("host.sync", mesh.HostSyncInput{Network: "office", HostID: "web-1"})
	e.held("web-1").key = lie["web-2"]
	e.pass()
	if e.held("web-1").key == lie["web-2"] {
		t.Error("after host.sync web-1 is not told")
	}
}

// TestLyingHost: what a host says again right after it was put right is put
// right less and less often.
func TestLyingHost(t *testing.T) {
	for what, says := range map[string]func(e *env) (host string){
		"a network that is no part of it": func(e *env) string {
			e.hosts["web-3"].status = mesh.HostStatus{Firewall: mesh.FirewallState{Installed: true, Active: true},
				Networks: []mesh.NetworkStatus{{Network: e.held("web-1").Network, Name: "office", Foreign: true}}}
			return "web-3"
		},
		"a peer that nobody gave it": func(e *env) string {
			s := e.holds("web-1")
			s.Networks[0].Peers = append(s.Networks[0].Peers, mesh.PeerStatus{PublicKey: controller.Key("stranger")})
			e.hosts["web-1"].status = s
			return "web-1"
		},
		"a rule that nobody made": func(e *env) string {
			s := e.holds("web-1")
			s.StrayRules = []mesh.StrayRule{{ID: mesh.RuleID("old", mesh.KindHosts), Label: "WireGuard office"}}
			e.hosts["web-1"].status = s
			return "web-1"
		},
	} {
		e := newEnv(t)
		e.up("web-1", "web-2")
		host, changes := says(e), 0
		for range 60 {
			for _, change := range e.passNow() {
				if strings.HasPrefix(change, host) {
					changes++
				}
			}
			e.clock.Advance(time.Minute)
		}
		if changes == 0 || changes > 2 {
			t.Errorf("a host that says it has %s is changed %d times in an hour", what, changes)
		}
	}

	// Whom a person removes goes at once, whatever the host has done before.
	e := newEnv(t)
	e.up("web-1", "web-2")
	e.run("device.add", phone("web-1"))
	e.pass()
	h := e.held("web-1")
	stranger := mesh.InterfacePeer{PublicKey: controller.Key("stranger"), Address: netip.MustParseAddr("10.83.7.200")}
	h.Peers = append(h.Peers, stranger)
	e.changed("with a stranger", e.pass(), "web-1 apply")
	for i, want := range [][]string{{"web-1 cut"}, nil, nil} { // once more at once, because it could be somebody who was removed
		h = e.held("web-1")
		h.Peers = append(slices.DeleteFunc(h.Peers, func(p mesh.InterfacePeer) bool { return p.PublicKey == stranger.PublicKey }), stranger)
		e.changed(fmt.Sprint("with him again, time ", i+1), e.pass(), want...)
	}
	e.run("device.remove", mesh.DeviceRemoveInput{Network: "office", Name: "phone"})
	e.pass()
	e.knows("web-1", "web-2")
}

func TestLocalHostKeepsKey(t *testing.T) {
	e := newEnv(t)
	e.up("ctl", "web-1", "web-2")
	keys := map[string]string{"ctl": e.held("ctl").key, "web-1": e.held("web-1").key}
	again := func(host string) (revoked, enrolled []string) {
		back := e.sessions[host]
		delete(e.sessions, host)
		e.sql(`UPDATE core_hosts SET state = 'revoked' WHERE id = ?`, host)
		revoked = e.pass()
		e.sql(`UPDATE core_hosts SET state = 'enrolled', enrolled_at = ? WHERE id = ?`, e.clock.Now().Format(time.RFC3339Nano), host)
		e.pass() // it is not there yet, and nobody gets its old key back
		if slices.Contains(e.peersOf("web-2"), keys[host]) != (host == "ctl") {
			t.Errorf("web-2 has the peers %q after %s was enrolled again", e.peersOf("web-2"), host)
		}
		e.sessions[host] = back
		return revoked, e.pass()
	}
	revoked, enrolled := again("ctl")
	e.changed("enroll-local has revoked the controller's own host", revoked)
	e.changed("its agent is enrolled again", enrolled)
	if e.held("ctl").key != keys["ctl"] {
		t.Error("the controller's own host has a new key")
	}

	revoked, enrolled = again("web-1")
	e.changed("a host is revoked", revoked, "ctl apply", "web-2 apply")
	e.changed("it is enrolled again", enrolled, "web-1 apply", "ctl apply", "web-2 apply")
	if e.held("web-1").key == keys["web-1"] {
		t.Error("a host that was revoked keeps its key")
	}
	e.knows("web-2", "ctl", "web-1")
	if got := e.notes(); got != "web-1 to be replaced: the host was revoked since it got this key" {
		t.Errorf("the audit log says\n%s", got)
	}

	// Its record from before comes back a minute later, and does not wait for an
	// hour: the new key was asked for.
	e.held("web-1").key = keys["web-1"]
	e.changed("with its former record", e.pass(), "web-1 apply", "ctl apply", "web-2 apply")
}

func TestKeyFlood(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	told := 0
	for i := range 60 {
		e.held("web-2").key = controller.Key(fmt.Sprint("flood ", i))
		if slices.Contains(e.pass(), "web-1 apply") {
			told++
		} else if m := e.member("web-2"); m.State != "key" || !strings.HasPrefix(m.Detail, "web-2 uses another key than Darkpanel knows. It is taken over in ") {
			t.Fatalf("after %d hours web-2 is %s: %s", i, m.State, m.Detail)
		}
		e.clock.Advance(time.Hour)
	}
	if told != 2 {
		t.Errorf("in 60 hours web-1 got %d new keys of web-2", told)
	}
	if got := e.notes(); strings.Count(got, "web-2 taken over: the host uses this key, and nobody told it to") != 2 {
		t.Errorf("the audit log says\n%s", got)
	}
	e.held("web-2").key = controller.Key("the last one")
	e.changed("with one more key", e.pass())
	e.run("host.sync", mesh.HostSyncInput{Network: "office", HostID: "web-2"})
	e.changed("after host.sync", e.pass(), "web-1 apply")
	e.knows("web-1", "web-2")
}

func TestPushWait(t *testing.T) {
	e := newEnv(t)
	e.create("web-1")
	tries := 0
	full := refuse(errcode.WireGuardPortInUse, "51820/udp is in use by dnsmasq", "web-1 apply")
	e.hosts["web-1"].refuses = func(what string) error {
		if what == "web-1 apply" {
			tries++
		}
		return full(what)
	}
	at := func(hours int) (tried []int) {
		for h := range hours {
			before := tries
			if e.passNow(); tries > before {
				tried = append(tried, h)
			}
			e.clock.Advance(time.Hour)
		}
		return tried
	}
	if got, want := at(104), []int{0, 1, 3, 7, 15, 31, 55, 79, 103}; !slices.Equal(got, want) {
		t.Errorf("web-1 is told after %d hours, want %d", got, want)
	}
	e.passNow()
	if m := e.member("web-1"); m.State != "refused" || m.RetryAt == nil || !m.RetryAt.Equal(e.clock.Now().Add(23*time.Hour)) {
		t.Errorf("web-1 is %+v", m)
	}
	e.run("network.update", mesh.NetworkUpdateInput{Network: "office", MTU: 1300})
	if got := at(3); !slices.Equal(got, []int{0, 1}) {
		t.Errorf("with another wish web-1 is told after %d hours", got)
	}
	e.run("host.sync", mesh.HostSyncInput{Network: "office", HostID: "web-1"})
	if got := at(3); !slices.Equal(got, []int{0, 1}) {
		t.Errorf("after host.sync web-1 is told after %d hours", got)
	}

	// A host that was busy or whose answer was lost is told again in the next pass.
	e.run("host.sync", mesh.HostSyncInput{Network: "office", HostID: "web-1"})
	for _, err := range []error{errcode.New(errcode.LockHeld, "lock wireguard is held"), errcode.New(errcode.HostOffline, "host is offline"), errors.New("connection reset by peer"),
		errcode.New(errcode.WireGuardAgentsUnknown, "the controller cannot tell now who is connected to it")} {
		e.hosts["web-1"].refuses = func(string) error { return err }
		e.pass()
		if m := e.member("web-1"); m.State != "working" {
			t.Errorf("after %v web-1 is %s: %s", err, m.State, m.Detail)
		}
	}
	e.hosts["web-1"].refuses, e.hosts["web-1"].loses = nil, "web-1 apply"
	if got := e.pass(); !slices.Contains(got, "web-1 apply") || e.member("web-1").State != "current" {
		t.Errorf("after a lost answer the pass changed %q, and web-1 is %+v", got, e.member("web-1"))
	}
}

func TestRepairBound(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	var repaired []int
	for i := range 8 * 6 {
		e.held("web-1").state = mesh.InterfaceDifferent
		if slices.Contains(e.passNow(), "web-1 apply") {
			repaired = append(repaired, i*10)
		}
		e.clock.Advance(10 * time.Minute)
	}
	e.held("web-1").state = mesh.InterfaceDifferent
	e.changed("hours before the next try", e.passNow())
	if m := e.member("web-1"); m.State != "working" || m.Detail != "Something on web-1 undoes what Darkpanel sets up there" || m.RetryAt == nil {
		t.Errorf("meanwhile web-1 is %+v", m)
	}
	if want := []int{0, 60, 180, 420}; !slices.Equal(repaired, want) {
		t.Errorf("web-1 is put right after %d minutes, want %d", repaired, want)
	}
	// A day as wanted, and it is put right at once and after an hour again.
	e.held("web-1").state = ""
	for range 34 {
		e.passNow()
		e.clock.Advance(time.Hour)
	}
	for _, want := range []string{"web-1 apply", "", "web-1 apply"} {
		e.held("web-1").state = mesh.InterfaceDifferent
		if got := strings.Join(e.passNow(), " "); got != want {
			t.Errorf("after a quiet day the pass changed %q, want %q", got, want)
		}
		e.clock.Advance(30 * time.Minute)
	}
}

// TestWaitsApart: a firewall that keeps refusing a rule keeps nobody from
// putting an interface back.
func TestWaitsApart(t *testing.T) {
	e := newEnv(t)
	const text = "the change would cut ssh from 203.0.113.7"
	e.hosts["web-2"].guard = text
	e.create("web-1", "web-2")
	for range 40 {
		e.passNow()
		e.clock.Advance(time.Hour)
	}
	e.held("web-2").state = mesh.InterfaceMissing
	if got := e.passNow(); !slices.Contains(got, "web-2 apply") {
		t.Errorf("the pass changed %q", got)
	}
	e.pass()
	if m := e.member("web-2"); m.State != "firewall" || m.Detail != text || m.Peers[0].State != "connected" {
		t.Errorf("web-2 is %+v", m)
	}
}

// TestAfterRestore: the controller goes back to a backup. Whoever was added
// since is cut off, and once added again is what he was, so that nothing has to
// change on a device.
func TestAfterRestore(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	tables := []string{"wireguard_networks", "wireguard_members", "wireguard_devices", "wireguard_device_hosts", "wireguard_removals"}
	for _, table := range tables {
		e.sql(`CREATE TABLE backup_` + table + ` AS SELECT * FROM ` + table)
	}
	e.run("host.add", mesh.HostAddInput{Network: "office", HostID: "web-3"})
	e.pass()
	e.run("device.add", phone("web-1", "web-3"))
	e.pass()
	was, host, key := e.device("phone"), e.member("web-3").Address, e.held("web-3").key

	e.sql(`DELETE FROM wireguard_networks`)
	for _, table := range tables {
		e.sql(`INSERT INTO ` + table + ` SELECT * FROM backup_` + table)
	}
	texts, err := coreactions.RestoreReferences(t.Context(), e.db.Read(), t0)
	if err != nil || len(texts) != 1 || !strings.HasPrefix(texts[0], "The WireGuard network office goes back to the backup of 2026-12-23 12:00 UTC. ") {
		t.Errorf("the release says %q, %v", texts, err)
	}
	e.pass()
	e.knows("web-1", "web-2")
	e.hosts["web-3"].check.Networks = []mesh.HeldNetwork{{Network: e.held("web-3").Network, Name: "office"}}
	e.run("host.add", mesh.HostAddInput{Network: "office", HostID: "web-3"})
	e.pass()
	again := phone("web-1", "web-3")
	again.PublicKey = was.PublicKey
	e.run("device.add", again)
	e.pass()
	e.knows("web-1", "web-2", "web-3", "phone")
	if is := e.device("phone"); is.Address != was.Address || e.member("web-3").Address != host || e.held("web-3").key != key {
		t.Errorf("the phone is back at %s and was at %s; web-3 at %s and was at %s; its key is the same: %t", is.Address, was.Address,
			e.member("web-3").Address, host, e.held("web-3").key == key)
	}
	e.sql(`DELETE FROM wireguard_networks`)
	if texts, err := coreactions.RestoreReferences(t.Context(), e.db.Read(), t0); err != nil || len(texts) > 0 {
		t.Errorf("without a network the release says %q, %v", texts, err)
	}
}

func TestHostileStatus(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	sound := e.holds("web-1").Networks[0]
	peer := func(i int) mesh.PeerStatus {
		return mesh.PeerStatus{PublicKey: controller.Key(fmt.Sprint(i)), Endpoint: netip.MustParseAddrPort("[2001:db8:aaaa:bbbb:cccc:dddd:eeee:ffff]:51820"),
			HandshakeAge: new(int64(60)), RX: 1 << 63, TX: 1 << 63}
	}
	says := func(networks ...mesh.NetworkStatus) string {
		t.Helper()
		e.hosts["web-1"].status = mesh.HostStatus{Networks: networks, Families: []string{"ipv4", "x"}, Docker: "maybe"}
		e.hosts["web-1"].refuses = func(string) error { return errcode.New(errcode.LockHeld, "busy") }
		e.pass()
		return e.column(`SELECT concat_ws(' ', json_array_length(observed, '$.peers'), json_extract(observed, '$.status.state'), json_extract(observed, '$.families'), json_extract(observed, '$.docker'))
			FROM wireguard_members WHERE host_id = 'web-1'`)
	}
	other := mesh.NetworkStatus{Network: "01KDHMZ8N0Q6M5R2V7T9X3W4YZ", Name: "lab"}

	full := sound
	full.Peers = nil
	for i := range 163 {
		full.Peers = append(full.Peers, peer(i))
	}
	eight := []mesh.NetworkStatus{full, full, full, full, full, full, full, full}
	for i := range 7 {
		eight[i].Network = strings.TrimSuffix(other.Network, "Z") + fmt.Sprint(i)
	}
	if got := says(eight...); got != `163 up ["ipv4"] ` {
		t.Errorf("of 8 networks with 163 peers %q is kept", got)
	}
	more := full
	more.Peers = append(slices.Clone(full.Peers), peer(163))
	if got := says(more); !strings.HasPrefix(got, "163 ") {
		t.Errorf("of 164 peers %q is kept", got)
	}
	nine := append(slices.Repeat([]mesh.NetworkStatus{other}, 8), sound)
	if got := says(nine...); got != `0 ["ipv4"] ` {
		t.Errorf("of the ninth network %q is kept", got)
	}

	odd := sound
	odd.PublicKey, odd.State, odd.Revision, odd.PathMTU = "none", "fine", strings.Repeat("x", 1<<20), -1
	odd.Peers = []mesh.PeerStatus{{PublicKey: "short"}, {PublicKey: sound.Peers[0].PublicKey, HandshakeAge: new(int64(-60)), Endpoint: netip.MustParseAddrPort("[fe80::1%" + strings.Repeat("x", 1<<17) + "]:1")}}
	if got := says(odd); got != `1  ["ipv4"] ` {
		t.Errorf("of an answer that makes no sense %q is kept", got)
	}
	m := e.member("web-1")
	if p := m.Peers[0]; m.PublicKey != sound.PublicKey || m.SuggestMTU != 0 || p.HandshakeAt != nil || p.Endpoint != "" {
		t.Errorf("web-1 is %+v", m)
	}
	// Whatever is no answer at all changes nothing.
	e.hosts["web-1"].fails = errors.New("cannot unmarshal")
	before := e.column(`SELECT observed || observed_at FROM wireguard_members WHERE host_id = 'web-1'`)
	e.pass()
	if e.column(`SELECT observed || observed_at FROM wireguard_members WHERE host_id = 'web-1'`) != before {
		t.Error("an answer that cannot be read is kept")
	}
}

func TestCopiedHost(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	m, id := e.hosts["web-1"], e.held("web-1").Network
	copied := *m.networks[id]
	copied.foreign = true
	e.hosts["web-3"].networks, e.hosts["web-3"].rules = map[string]*held{id: &copied}, map[string]model.Rule{}
	for id, r := range m.rules {
		e.hosts["web-3"].rules[id] = r
	}
	e.changed("with a copy of web-1", e.pass(), "web-3 remove", "web-3 rules")
	if c := e.hosts["web-3"]; len(c.networks) > 0 || len(c.rules) > 0 {
		t.Errorf("the copy keeps %+v", c.kept)
	}
	if list := get[mesh.NetworkList](e, "network.list", mesh.NoInput{}); len(list.Removals) > 0 {
		t.Errorf("it still has to drop %+v", list.Removals)
	}

	// A copy that is a host of the network gets a key of its own.
	e.run("host.add", mesh.HostAddInput{Network: "office", HostID: "web-3"})
	again := copied
	e.hosts["web-3"].networks[id] = &again
	e.pass()
	if e.held("web-3").key == copied.key || e.held("web-1").key != copied.key {
		t.Error("the copy and its original have one key")
	}
	e.knows("web-2", "web-1", "web-3")
}

func TestRulesPush(t *testing.T) {
	e := newEnv(t)
	in := office("web-1", "web-2", "web-3")
	in.Hosts[1].Endpoint = "none"
	e.run("network.create", in)
	id := e.column(`SELECT id FROM wireguard_networks`)
	// A person has opened the port of web-3 by hand, and let the devices in on the Firewall page.
	const byHand, onPage = "manual-0123456789abcdef", "01J00000000000000000000077"
	others := map[string]model.Rule{byHand: mesh.Rule(mesh.KindPort, id, "office", netip.MustParsePrefix(in.Range), 51820),
		onPage: mesh.Rule(mesh.KindDevices, id, "office", netip.MustParsePrefix(in.Range), 0)}
	for rid, r := range others {
		r.ID, r.Comment = rid, "WireGuard office"
		others[rid] = r
	}
	e.hosts["web-3"].rules, e.hosts["web-3"].networks = maps.Clone(others), map[string]*held{}
	want := func(what, web1, web2, web3 string) {
		t.Helper()
		e.pass()
		e.changed(what, e.pass())
		for host, want := range map[string]string{"web-1": web1, "web-2": web2, "web-3": web3} {
			if got := e.has(host); got != want {
				t.Errorf("%s: %s has the rules %q, want %q", what, host, got, want)
			}
		}
	}
	want("new", "port hosts", "hosts", "hosts")
	e.sql(`UPDATE wireguard_members SET port = 51821 WHERE host_id = 'web-1'`) // as when it is removed and added again at once
	e.pass()
	want("on another port", "port hosts", "hosts", "hosts")
	if r := e.hosts["web-1"].rules[mesh.RuleID(id, mesh.KindPort)]; r.ToPort != "51821" {
		t.Errorf("web-1 opens the port %s", r.ToPort)
	}
	if m := e.member("web-3"); m.PortRule != "other" || m.PortState != "other" || m.State != "current" {
		t.Errorf("web-3 is %+v", m)
	}
	e.run("device.add", phone("web-1", "web-3"))
	want("with a device that may reach open ports only", "port hosts", "hosts", "hosts")
	e.run("network.update", mesh.NetworkUpdateInput{Network: "office", DevicesOpen: yes(), HostsOpen: no()})
	want("with the other switch", "port devices", "", "")
	if m := e.member("web-3"); m.DevicesRule != "other" || m.State != "current" {
		t.Errorf("with a rule of the Firewall page web-3 is %+v", m)
	}
	e.run("device.remove", mesh.DeviceRemoveInput{Network: "office", Name: "phone"})
	want("without the device", "port", "", "")
	e.run("host.update", mesh.HostUpdateInput{Network: "office", HostID: "web-2", Endpoint: "203.0.113.2"})
	e.run("host.update", mesh.HostUpdateInput{Network: "office", HostID: "web-1", Endpoint: "none"})
	want("with other addresses", "", "port", "")
	e.run("network.delete", mesh.NetworkDeleteInput{Network: "office"})
	e.pass()
	for name, m := range e.hosts {
		left := map[string]model.Rule{}
		if name == "web-3" {
			left = others
		}
		if !maps.Equal(m.rules, left) || len(m.networks) > 0 {
			t.Errorf("%s keeps %+v, want the rules %+v", name, m.kept, left)
		}
	}
	// Without UFW no rule is sent, nor to a firewall that Darkpanel cannot change.
	e.hosts["web-1"].check.Firewall = mesh.FirewallState{}
	e.hosts["web-2"].refuses = refuse(errcode.FirewallUnsupportedConfiguration, "UFW is managed by another tool", "web-2 rules")
	in = office("web-1", "web-2")
	in.Name = "lab"
	e.clock.Advance(10 * time.Minute)
	e.run("network.create", in)
	e.pass()
	e.changed("the hosts of a network without rules", e.pass())
	for _, m := range get[mesh.NetworkDetails](e, "network.get", mesh.NetworkGetInput{Network: "lab"}).Members {
		if m.State != "current" || m.Firewall != "unmanaged" {
			t.Errorf("%s is %+v", m.Host, m)
		}
	}
}

// TestOutdatedRule: a rule that is there under its id and is not the wanted one is
// replaced, but for one of which a person has deleted a half.
func TestOutdatedRule(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	web1, id := e.hosts["web-1"], mesh.RuleID(e.held("web-1").Network, mesh.KindPort)
	// It moves to another port while the guard keeps the rule for the old one.
	e.sql(`UPDATE wireguard_members SET port = 51821 WHERE host_id = 'web-1'`)
	web1.guard = "the change would cut wireguard wg-office udp from 203.0.113.2 to 203.0.113.1:51820 on eth0"
	e.pass()
	if m := e.member("web-1"); m.PortRule != "refused" || m.PortState != "closed" || web1.rules[id].ToPort != "51820" || e.held("web-1").Port != 51821 {
		t.Errorf("while the guard refuses web-1 opens %s, listens on %d and is %+v", web1.rules[id].ToPort, e.held("web-1").Port, m)
	}
	web1.guard = ""
	e.clock.Advance(time.Hour)
	e.changed("the old rule goes", e.pass(), "web-1 rules")
	e.changed("and the new one comes", e.pass(), "web-1 rules")
	e.changed("then", e.pass())
	if m := e.member("web-1"); m.PortRule != "placed" || m.PortState != "open" || m.State != "current" || web1.rules[id].ToPort != "51821" {
		t.Errorf("web-1 opens %s and is %+v", web1.rules[id].ToPort, m)
	}

	half := web1.rules[id]
	half.Family = model.FamilyV4
	web1.rules[id] = half
	e.changed("a person has deleted one half of the rule", e.pass())
	e.clock.Advance(25 * time.Hour)
	e.changed("a day later", e.pass())
	if m := e.member("web-1"); m.PortRule != "deleted" || m.State != "current" {
		t.Errorf("web-1 is %+v", m)
	}
	e.run("host.sync", mesh.HostSyncInput{Network: "office", HostID: "web-1"})
	e.changed("a person wants it back", e.pass(), "web-1 rules")
	e.changed("and has it", e.pass(), "web-1 rules")
	if m := e.member("web-1"); m.PortRule != "placed" || web1.rules[id].Family != model.FamilyBoth {
		t.Errorf("web-1 has the rule %+v and is %+v", web1.rules[id], m)
	}
}

func TestUnwantedRulesGo(t *testing.T) {
	e := newEnv(t)
	// Two rules that a network of the same name left, and one of another network.
	left := model.Rule{Comment: "WireGuard office"}
	e.hosts["web-1"].rules = map[string]model.Rule{mesh.RuleID("old", mesh.KindHosts): left, mesh.RuleID("old", mesh.KindPort): left,
		mesh.RuleID("other", mesh.KindHosts): {Comment: "WireGuard lab"}}
	e.hosts["web-1"].networks = map[string]*held{}
	e.up("web-1", "web-2")
	if got := len(e.hosts["web-1"].rules); got != 3 || e.has("web-1") != "port hosts" {
		t.Errorf("web-1 has %d rules, %q of them for the network", got, e.has("web-1"))
	}

	const text = "the change would cut ssh from 203.0.113.7"
	e.hosts["web-1"].guard = text
	e.run("network.update", mesh.NetworkUpdateInput{Network: "office", HostsOpen: no()})
	e.pass()
	refused := func(what string) {
		t.Helper()
		if m := e.member("web-1"); m.State != "firewall" || m.Detail != text || m.RetryAt == nil || m.HostsRule != "refused" || e.has("web-1") != "port hosts" {
			t.Errorf("%s web-1 is %+v", what, m)
		}
	}
	refused("after the refusal")
	e.run("host.sync", mesh.HostSyncInput{Network: "office", HostID: "web-1"})
	e.pass()
	refused("after host.sync")
	e.hosts["web-1"].guard = ""
	e.changed("before the hour is over", e.pass())
	e.clock.Advance(time.Hour)
	e.changed("after it", e.pass(), "web-1 rules")
	if m := e.member("web-1"); m.State != "current" || e.has("web-1") != "port" {
		t.Errorf("once the firewall took it web-1 has the rules %q and is %+v", e.has("web-1"), m)
	}
}

func TestDeletedRuleStays(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	delete(e.hosts["web-1"].rules, mesh.RuleID(e.held("web-1").Network, mesh.KindHosts))
	e.changed("a person has deleted a rule", e.pass())
	if m := e.member("web-1"); m.HostsRule != "deleted" || m.State != "current" {
		t.Errorf("web-1 is %+v", m)
	}
	for what, change := range map[string]func(h *held){
		"its unit is stopped, or that of an older agent":  func(h *held) { h.stopped = true },
		"its unit was stopped, and the interface with it": func(h *held) { h.stopped, h.state = true, mesh.InterfaceMissing },
		"its unit could not be written":                   func(h *held) { h.noUnit = true },
	} {
		e.clock.Advance(25 * time.Hour)
		e.pass()
		change(e.held("web-1"))
		e.changed(what, e.pass(), "web-1 apply")
		if m := e.member("web-1"); m.HostsRule != "deleted" || e.has("web-1") != "port" {
			t.Errorf("%s: web-1 has the rules %q and is %+v", what, e.has("web-1"), m)
		}
	}
	e.run("device.add", phone("web-1"))
	e.run("network.update", mesh.NetworkUpdateInput{Network: "office", DevicesOpen: yes()})
	e.changed("another rule of the network is added", e.pass(), "web-1 rules", "web-1 apply")
	if got := e.has("web-1"); got != "port devices" {
		t.Errorf("web-1 has the rules %q", got)
	}
	sync := mesh.HostSyncInput{Network: "office", HostID: "web-1"}
	e.says(e.planned("host.sync", sync), "+ firewall rule on web-1: allow every port for hosts, 10.83.7.0/25 on wg-office")
	e.run("host.sync", sync)
	e.changed("a person wants it back", e.pass(), "web-1 rules")
	if got := e.has("web-1"); got != "port hosts devices" {
		t.Errorf("web-1 has the rules %q", got)
	}
}

func TestLostRulesReturn(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	for what, change := range map[string]func(h *held){
		"put back to an older image":              func(h *held) { h.Revision = "older" },
		"uninstalled with --keep-data, and again": func(h *held) { h.noUnit, h.state = true, mesh.InterfaceMissing },
	} {
		e.clock.Advance(25 * time.Hour)
		e.pass()
		change(e.held("web-1"))
		clear(e.hosts["web-1"].rules)
		e.changed(what, e.pass(), "web-1 rules", "web-1 apply")
		if got := e.has("web-1"); got != "port hosts" {
			t.Errorf("%s: web-1 has the rules %q", what, got)
		}
	}
	// A host that was cut has an empty revision and still its rules.
	e.held("web-1").Revision = ""
	clear(e.hosts["web-1"].rules)
	e.clock.Advance(25 * time.Hour)
	e.changed("after a cut", e.pass(), "web-1 apply")
}

func TestGuardRefusesRules(t *testing.T) {
	e := newEnv(t)
	const text = "the change would cut ssh from 203.0.113.7"
	e.hosts["web-2"].guard = text
	e.create("web-1", "web-2")
	e.pass()
	e.pass()
	m := e.member("web-2")
	if m.State != "firewall" || m.Detail != text || m.RetryAt == nil || !m.RetryAt.Equal(e.clock.Now().Add(time.Hour-10*time.Second)) || m.PortRule != "refused" {
		t.Errorf("web-2 is %+v", m)
	}
	if m.Peers[0].State != "connected" || e.has("web-2") != "" {
		t.Errorf("its interface is not set up, or it has the rules %q", e.has("web-2"))
	}
	if n := e.office().Network; n.State != "attention" || n.StateDetail != "The firewall of web-2 refused the rule for 51820/udp" {
		t.Errorf("the network is %+v", n)
	}
	for _, o := range e.plans {
		if strings.Contains(string(o.input), "overrides") {
			t.Errorf("the service overrides a guard: %s", o.input)
		}
	}
}

func TestUnknownNetwork(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	const other = "01KDHMZ8N0Q6M5R2V7T9X3W4YZ"
	unknown := held{InterfaceApplyInput: mesh.InterfaceApplyInput{Network: other, Name: "office", Address: netip.MustParsePrefix("10.83.7.9/24")}, key: controller.Key("x")}
	e.hosts["web-3"].networks = map[string]*held{other: &unknown}
	e.hosts["web-3"].rules = map[string]model.Rule{mesh.RuleID(other, mesh.KindHosts): {Comment: "WireGuard office"}}
	e.hosts["web-3"].check.Networks = []mesh.HeldNetwork{{Network: other, Name: "office"}}
	e.changed("with a host that holds a network nobody here knows", e.pass())
	host := mesh.HostGetInput{HostID: "web-3"}
	if got := get[mesh.HostDetails](e, "host.get", host).Others; len(got) != 1 || got[0].Name != "office" {
		t.Errorf("web-3 lists %+v", got)
	}
	e.hosts["web-3"].guard = "the change would cut ssh from 203.0.113.7"
	e.run("host.clear", mesh.HostClearInput{Network: other, HostID: "web-3"})
	e.changed("while its firewall refuses", e.pass(), "web-3 remove")
	if r := get[mesh.HostDetails](e, "host.get", host).Removals; len(r) != 1 || r[0].State != "refused" || r[0].Detail != e.hosts["web-3"].guard || r[0].RetryAt == nil {
		t.Errorf("web-3 still has to drop %+v", r)
	}
	e.hosts["web-3"].guard = ""
	e.changed("before the hour is over", e.pass())
	e.run("host.clear", mesh.HostClearInput{Network: other, HostID: "web-3"})
	e.changed("cleared", e.pass(), "web-3 remove", "web-3 rules")
	if got := get[mesh.HostDetails](e, "host.get", host); len(got.Others) > 0 || len(got.Removals) > 0 {
		t.Errorf("web-3 lists %s", short(got))
	}
	e.hosts["web-3"].check.Networks = nil
	e.run("network.delete", mesh.NetworkDeleteInput{Network: "office"})
	e.pass()
	in := office("web-1", "web-3")
	in.HostsOpen = no()
	e.clock.Advance(10 * time.Minute)
	e.run("network.create", in)
	e.pass()
	e.pass()
	for _, host := range []string{"web-1", "web-3"} {
		if got := len(e.hosts[host].rules); got != 1 || e.has(host) != "port" {
			t.Errorf("%s has %d rules, %q of them for the new network", host, got, e.has(host))
		}
	}
}

func TestModuleOff(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	module := func(on int) {
		e.sql(`UPDATE core_module_state SET enabled = ? WHERE host_id = 'web-2' AND module_id = 'wireguard'`, on)
	}
	module(0)
	e.run("network.update", mesh.NetworkUpdateInput{Network: "office", MTU: 1300})
	e.changed("with the module off on web-2", e.pass(), "web-1 apply")
	if m := e.member("web-2"); m.State != "off" || m.Detail != "Turned off on this host" || e.held("web-2").MTU != 1420 {
		t.Errorf("web-2 is %+v", m)
	}
	module(1)
	e.changed("with the module on again", e.pass(), "web-2 apply")
	if m := e.member("web-2"); m.State != "current" || e.held("web-2").MTU != 1300 {
		t.Errorf("web-2 is %+v", m)
	}
	module(0)
	e.run("host.remove", mesh.HostRemoveInput{Network: "office", HostID: "web-2"})
	e.changed("a host leaves whose module is off", e.pass(), "web-1 apply")
	if r := get[mesh.NetworkList](e, "network.list", mesh.NoInput{}).Removals; len(r) != 1 || r[0].State != "off" {
		t.Errorf("web-2 has to drop %+v", r)
	}
	module(1)
	e.changed("and its module is on again", e.pass(), "web-2 remove", "web-2 rules")
}
