package controller_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/controller"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

func yes() *bool { return new(true) }

func no() *bool { return new(false) }

func phone(hosts ...string) mesh.DeviceAddInput {
	return mesh.DeviceAddInput{Network: "office", Name: "phone", Hosts: hosts}
}

const cutOff = "web-2 reaches the controller through the network office, and this change would cut it off. Enroll it again with another controller address, or revoke it"

func TestAgentPath(t *testing.T) {
	e := newEnv(t)
	e.create("ctl", "web-1", "web-2")
	e.settle(nil)
	at := e.member("web-2").Address
	closing := mesh.NetworkUpdateInput{Network: "office", HostsOpen: no()}
	leaving := map[string]any{"network.delete": mesh.NetworkDeleteInput{Network: "office"}, "network.update": closing}
	refused := func(what string) {
		e.Helper()
		if !e.member("web-2").ControllerPath || e.member("web-1").ControllerPath {
			t.Errorf("%s: the page does not say who reaches the controller through the network", what)
		}
		for action, in := range leaving {
			_, err := e.plan(action, in)
			e.refused(err, errcode.WireGuardAgentPath, cutOff)
		}
		for _, host := range []string{"ctl", "web-2"} {
			_, err := e.plan("host.remove", mesh.HostRemoveInput{Network: "office", HostID: host})
			e.refused(err, errcode.WireGuardAgentPath, cutOff)
		}
		e.planned("host.remove", mesh.HostRemoveInput{Network: "office", HostID: "web-1"})
	}
	e.sessions["web-2"] = netip.MustParseAddr(at)
	refused("online")

	delete(e.sessions, "web-2")
	e.settle(func(host string, o *controller.Observation) { o.ControllerPath = host == "web-2" })
	refused("offline")

	// The controller's own host cannot move away from under web-2, but to where
	// web-2 has found it already.
	move := mesh.HostUpdateInput{Network: "office", HostID: "ctl", Endpoint: "198.51.100.7:51820"}
	_, err := e.plan("host.update", move)
	e.refused(err, errcode.WireGuardAgentPath, cutOff)
	e.settle(func(host string, o *controller.Observation) {
		if o.ControllerPath = host == "web-2"; o.ControllerPath {
			o.Peers = []controller.ObservedPeer{{PublicKey: controller.Key("ctl"), Endpoint: netip.MustParseAddrPort("198.51.100.7:51820")}}
		}
	})
	e.run("host.update", move)

	e.sql(`UPDATE core_hosts SET state = 'revoked' WHERE id = 'web-2'`)
	for action, in := range leaving {
		e.planned(action, in)
	}
}

func TestPanelLockout(t *testing.T) {
	e := newEnv(t)
	e.create("ctl", "web-1", "web-2")
	e.run("network.update", mesh.NetworkUpdateInput{Network: "office", DevicesOpen: yes()})
	e.settle(nil)
	e.run("device.add", phone("ctl", "web-1"))
	device, host := e.device("phone").Address, e.member("web-1").Address
	const elsewhere = "203.0.113.77"
	for _, tt := range []struct {
		action, from string
		in           func(core.Guarded) any
		ends         bool
	}{
		{"network.delete", device, func(g core.Guarded) any { return mesh.NetworkDeleteInput{Network: "office", Guarded: g} }, true},
		{"network.update", device, func(g core.Guarded) any {
			return mesh.NetworkUpdateInput{Network: "office", DevicesOpen: no(), Guarded: g}
		}, true},
		{"network.update", device, func(g core.Guarded) any {
			return mesh.NetworkUpdateInput{Network: "office", HostsOpen: no(), Guarded: g}
		}, false},
		{"network.update", host, func(g core.Guarded) any {
			return mesh.NetworkUpdateInput{Network: "office", HostsOpen: no(), Guarded: g}
		}, true},
		{"host.remove", device, func(g core.Guarded) any { return mesh.HostRemoveInput{Network: "office", HostID: "ctl", Guarded: g} }, true},
		{"host.remove", device, func(g core.Guarded) any { return mesh.HostRemoveInput{Network: "office", HostID: "web-1", Guarded: g} }, false},
		{"host.remove", host, func(g core.Guarded) any { return mesh.HostRemoveInput{Network: "office", HostID: "web-1", Guarded: g} }, true},
		{"device.remove", device, func(g core.Guarded) any { return mesh.DeviceRemoveInput{Network: "office", Name: "phone", Guarded: g} }, true},
		{"device.remove", elsewhere, func(g core.Guarded) any { return mesh.DeviceRemoveInput{Network: "office", Name: "phone", Guarded: g} }, false},
	} {
		from := core.Guarded{Guard: &core.GuardContext{Client: &core.Peer{Addr: netip.MustParseAddr(tt.from)}, Complete: true}}
		p := e.planned(tt.action, tt.in(from))
		want := core.Guard{ID: "wireguard.lockout", OK: true, Message: "This change does not end your way to the panel.", Overridable: true}
		if tt.ends {
			want.OK, want.Message = false, "You use the panel from "+tt.from+", through this network. This change ends that."
		}
		if len(p.Guards) != 1 || p.Guards[0] != want {
			t.Errorf("%s from %s is guarded by %+v, want %+v", tt.action, tt.from, p.Guards, want)
		}
		if !tt.ends {
			continue
		}
		if _, err := e.apply(p); errcode.From(err).Code != errcode.PlanGuardFailed {
			t.Errorf("%s from %s is applied: %v", tt.action, tt.from, err)
		}
		from.Overrides = []string{"wireguard.lockout"}
		if p := e.planned(tt.action, tt.in(from)); !p.Guards[0].OK || !p.Guards[0].Overridden {
			t.Errorf("%s with the override: %+v", tt.action, p.Guards)
		}
	}
	// Who plans at home and applies through the network is told as well.
	p := e.planned("network.delete", mesh.NetworkDeleteInput{Network: "office"})
	ctx := core.WithClientPeer(e.Context(), core.Peer{Addr: netip.MustParseAddr(device)})
	if _, err := e.engine.Apply(ctx, admin, p.PlanID, core.ApplyOptions{Confirmation: "office"}); errcode.From(err).Code != errcode.PlanStateChanged {
		t.Errorf("an apply through the network answers %v", err)
	}
}

func TestDeviceRefused(t *testing.T) {
	e := newEnv(t)
	in := office("web-1", "web-2")
	in.Hosts[1].Endpoint = "none"
	e.run("network.create", in)
	_, err := e.plan("device.add", phone("web-1"))
	e.refused(err, errcode.WireGuardNotReady, "/hosts/0 web-1 has not set the network up yet")
	e.settle(nil)
	_, err = e.plan("device.add", phone("web-1", "web-2"))
	e.refused(err, errcode.WireGuardNotReady, "/hosts/1 web-2 has no address a device can reach")
	nine := make([]string, 9)
	for i := range nine {
		nine[i] = fmt.Sprint(i)
	}
	if _, err = e.plan("device.add", phone(nine...)); errcode.From(err).Code != errcode.InvalidInput || len(errcode.From(err).Fields) != 1 {
		t.Errorf("a device with nine hosts: %v", err)
	}
	own := phone("web-1")
	for key, text := range map[string]string{controller.Key("web-2"): "this is a key of web-2", "none": "Enter the 44 characters of a WireGuard public key."} {
		own.PublicKey = key
		_, err = e.plan("device.add", own)
		e.refused(err, errcode.InvalidInput, "/publicKey "+text)
	}
	own.PublicKey = controller.Key("phone")
	v := e.run("device.add", own)
	var out mesh.DeviceAdded
	if err := json.Unmarshal(v.Output, &out); err != nil || !strings.Contains(out.Config, "PrivateKey = the private key of this device\n") {
		t.Errorf("the configuration of a device with a key of its own is %q, %v", out.Config, err)
	}
	own.Name = "laptop"
	_, err = e.plan("device.add", own)
	e.refused(err, errcode.InvalidInput, "/publicKey this is a key of phone")
}

func TestDeviceKeyShownOnce(t *testing.T) {
	e := newEnv(t)
	e.create("web-1", "web-2")
	e.settle(nil)
	v := e.run("device.add", phone("web-1", "web-2"))
	var out mesh.DeviceAdded
	if err := json.Unmarshal(v.Output, &out); err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(out.Config, "PrivateKey = ")
	text, rest, _ := strings.Cut(rest, "\n")
	key, err := wg.ParseKey(text)
	if err != nil {
		t.Fatalf("the configuration is %q", out.Config)
	}
	if public, err := key.Public(); err != nil || public.Text() != e.device("phone").PublicKey {
		t.Errorf("the key in the configuration is not that of the device: %v", err)
	}
	want := "Address = 10.83.7.129/32\n\n[Peer]\nPublicKey = " + controller.Key("web-1") + "\nAllowedIPs = 10.83.7.1/32\nEndpoint = 203.0.113.1:51820\n" +
		"\n[Peer]\nPublicKey = " + controller.Key("web-2") + "\nAllowedIPs = 10.83.7.2/32\nEndpoint = 203.0.113.2:51820\n"
	if rest != want {
		t.Errorf("the configuration goes on with\n%s\nwant\n%s", rest, want)
	}

	again, err := e.engine.Change(t.Context(), v.ID)
	if err != nil {
		t.Fatal(err)
	}
	entries, _, err := e.audit.List(t.Context(), core.AuditQuery{})
	if err != nil || len(entries) == 0 {
		t.Fatalf("%d audit entries, %v", len(entries), err)
	}
	kept, _ := json.Marshal([]any{again, entries})
	kept = append(kept, e.log.Bytes()...)
	for _, file := range []string{e.file, e.file + "-wal"} {
		raw, err := os.ReadFile(file) //nolint:gosec // G304: a file of the test
		if err != nil {
			t.Fatal(err)
		}
		kept = append(kept, raw...)
	}
	if !bytes.Contains(kept, []byte(e.device("phone").PublicKey)) {
		t.Error("the search does not find the public key, so it says nothing about the private one")
	}
	if bytes.Contains(kept, []byte(text)) || bytes.Contains(kept, key[:]) {
		t.Error("the private key was kept")
	}
}

func TestNameAfterDelete(t *testing.T) {
	e := newEnv(t)
	e.create("web-1", "web-2")
	e.settle(nil)
	delete(e.sessions, "web-1")
	p := e.planned("network.delete", mesh.NetworkDeleteInput{Network: "office"})
	e.says(p, "  web-1 is offline and keeps the interface until it is back; the others stop talking to it now")
	if p.Confirmation != "office" {
		t.Errorf("the phrase is %q", p.Confirmation)
	}
	if v, err := e.apply(p); err != nil || v.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, v.Error)
	}
	list := get[mesh.NetworkList](e, "network.list", mesh.NoInput{})
	if len(list.Networks) != 0 || len(list.Removals) != 2 || list.Removals[0].Host != "web-1" || list.Removals[0].Detail != "When web-1 is back" ||
		list.Removals[1].State != "working" {
		t.Errorf("after the deletion the list is %+v", list)
	}
	e.sessions["web-1"] = netip.MustParseAddr("203.0.113.1")
	_, err := e.plan("network.create", office("web-1", "web-3"))
	e.refused(err, errcode.WireGuardNameInUse, "/hosts/0 web-1 still has to drop the network office that was deleted")
	e.create("web-3")
	e.sql(`DELETE FROM wireguard_removals WHERE host_id = 'web-1'`)
	e.run("host.add", mesh.HostAddInput{Network: "office", HostID: "web-1"})
}

// byHand is how a plan says to cut a device off at a host that cannot be told.
func byHand(host string) string {
	return " To cut it there by hand: systemctl disable --now darkpanel-wg-office. That takes " + host + " out of the whole network until Darkpanel sets it up again"
}

func TestDeviceRemoval(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2", "web-3")
	add := phone("web-1", "web-2", "web-3")
	e.run("device.add", add)
	e.pass()
	web1 := e.sessions["web-1"]
	module := func(on int) {
		e.sql(`UPDATE core_module_state SET enabled = ? WHERE host_id = 'web-2' AND module_id = 'wireguard'`, on)
	}
	delete(e.sessions, "web-1")
	module(0)
	remove := mesh.DeviceRemoveInput{Network: "office", Name: "phone"}
	p := e.planned("device.remove", remove)
	e.says(p, "  web-1 is offline and lets phone in until it is back."+byHand("web-1"), "  web-2 has WireGuard turned off and lets phone in until it is on again."+byHand("web-2"))
	if v, err := e.apply(p); err != nil || v.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, v.Error)
	}
	if got := e.device("phone"); got.State != "removed" || got.Detail != "Removed; web-1, web-2 and web-3 still let it in" || got.Hosts[0].Hint != "web-1 is offline" ||
		got.Hosts[1].Hint != "WireGuard is turned off on web-2" {
		t.Errorf("a device that was just removed is %+v", got)
	}
	if n := e.office().Network.Devices; n != 0 {
		t.Errorf("the network counts %d devices", n)
	}
	want := func(what, detail string) {
		t.Helper()
		e.pass()
		e.pass()
		if got := e.device("phone"); got.Detail != detail {
			t.Errorf("%s the device reads %q, want %q", what, got.Detail, detail)
		}
	}
	want("once web-3 has dropped it", "Removed; web-1 and web-2 still let it in")
	module(1)
	want("once web-2 has too", "Removed; web-1 still lets it in")
	gone := func(what string) {
		t.Helper()
		e.pass()
		e.pass()
		if left := e.column(`SELECT name FROM wireguard_devices`); left != "" {
			t.Errorf("%s: %s is still there", what, left)
		}
	}
	e.sessions["web-1"] = web1
	gone("every host has dropped it")

	// A host that is revoked is not waited for.
	e.run("device.add", add)
	e.pass()
	delete(e.sessions, "web-1")
	e.run("device.remove", remove)
	want("with web-1 offline again", "Removed; web-1 still lets it in")
	e.sql(`UPDATE core_hosts SET state = 'revoked' WHERE id = 'web-1'`)
	gone("the last one that lets it in is revoked")
}

// TestDeviceNeverTold: a host that never heard of a device does not let it in,
// and nobody has to cut it off there.
func TestDeviceNeverTold(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	from := e.sessions["web-1"]
	delete(e.sessions, "web-1")
	e.run("device.add", phone("web-1", "web-2"))
	e.pass()
	remove := mesh.DeviceRemoveInput{Network: "office", Name: "phone"}
	p := e.planned("device.remove", remove)
	for _, l := range lines(p) {
		if strings.Contains(l, "web-1 is offline") || strings.Contains(l, "systemctl") {
			t.Errorf("the plan says %q", l)
		}
	}
	if v, err := e.apply(p); err != nil || v.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, v.Error)
	}
	if got := e.device("phone"); got.Detail != "Removed; web-2 still lets it in" {
		t.Errorf("the device reads %q", got.Detail)
	}
	e.pass()
	e.pass()
	if left := e.column(`SELECT name FROM wireguard_devices`); left != "" {
		t.Errorf("%s is still there", left)
	}

	// One that was told and gave no answer may let it in.
	e.sessions["web-1"] = from
	e.pass()
	e.run("device.add", phone("web-1"))
	e.hosts["web-1"].loses = "web-1 apply"
	e.hosts["web-1"].refuses = func(string) error {
		e.hosts["web-1"].fails = errors.New("connection reset by peer")
		return nil
	}
	e.pass()
	delete(e.sessions, "web-1")
	e.says(e.planned("device.remove", remove), "  web-1 is offline and lets phone in until it is back."+byHand("web-1"))
}

// TestSilentHost: a host that is connected and does not say what it holds is
// not offline.
func TestSilentHost(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	e.run("device.add", phone("web-1", "web-2"))
	e.pass()
	fails := func(err error) {
		e.hosts["web-1"].fails = err
		for range 25 {
			e.pass()
		}
	}
	fails(errcode.New(errcode.HostVersionUnsupported, "agent version 0.1.0 is outside the support window"))
	if m := e.member("web-1"); m.State != "old" || m.Detail != "Update its agent" {
		t.Errorf("a host with an agent that is too old is %+v", m)
	}
	if n := e.office().Network; n.State != "waiting" || n.StateDetail != "The agent of web-1 is too old" {
		t.Errorf("the network is %+v", n)
	}
	fails(errcode.New(errcode.Internal, "Internal error")) // which is all that an agent says of it
	if m := e.member("web-1"); m.State != "silent" || m.Detail != "It does not say what it holds: Internal error; the log of its agent says more" || m.Since == nil {
		t.Errorf("a host that fails is %+v", m)
	}
	if n := e.office().Network; n.State != "waiting" || n.StateDetail != "web-1 does not answer" {
		t.Errorf("the network is %+v", n)
	}
	e.says(e.planned("device.remove", mesh.DeviceRemoveInput{Network: "office", Name: "phone"}), "  web-1 does not answer and lets phone in until it does."+byHand("web-1"))
	e.run("host.remove", mesh.HostRemoveInput{Network: "office", HostID: "web-1"})
	if r := get[mesh.NetworkList](e, "network.list", mesh.NoInput{}).Removals; len(r) != 1 || r[0].State != "silent" || r[0].Detail != "When web-1 answers again" {
		t.Errorf("web-1 has to drop %+v", r)
	}
	fails(nil)
	if got := len(e.hosts["web-1"].networks); got != 0 {
		t.Errorf("once it answers web-1 keeps %d networks", got)
	}
}

func TestDeviceState(t *testing.T) {
	e := newEnv(t)
	e.create("web-1", "web-2")
	e.settle(nil)
	e.clock.Advance(time.Hour)
	e.run("device.add", phone("web-1"))
	want := func(what, state, detail string) {
		e.Helper()
		if got := e.device("phone"); got.State != state || got.Detail != detail {
			t.Errorf("%s: %s, %q; want %s, %q", what, got.State, got.Detail, state, detail)
		}
	}
	// silent is an answer in which the last session began a while ago, or never.
	silent := func(ago time.Duration) {
		e.Helper()
		e.settle(func(_ string, o *controller.Observation) {
			at := int64(0)
			if ago != 0 {
				at = e.clock.Now().Add(-ago).Unix()
			}
			o.Peers = []controller.ObservedPeer{{PublicKey: e.device("phone").PublicKey, Handshake: at}}
		})
	}
	silent(0)
	want("new", "never", "Never connected")
	e.settle(nil)
	want("in use", "connected", "Connected")
	e.clock.Advance(3 * time.Hour)
	silent(3 * time.Hour)
	want("asleep", "seen", "Last seen 3 h ago")

	move := mesh.HostUpdateInput{Network: "office", HostID: "web-1", Endpoint: "198.51.100.9:443"}
	e.says(e.planned("host.update", move), "- web-1 in office: reached at 203.0.113.1:51820", "+ web-1 in office: reached at 198.51.100.9:443",
		"  phone needs the new address of web-1 afterwards")
	e.run("host.update", move)
	silent(0)
	want("after its host has moved", "old-address", "Needs the new address of web-1")
	e.clock.Advance(time.Hour)
	silent(5 * time.Minute)
	want("with the new address", "seen", "Last seen 5 min ago")
	e.sql(`UPDATE wireguard_members SET public_key = ?, key_since = ? WHERE host_id = 'web-1'`, controller.Key("new"), e.clock.Now().Unix())
	silent(5 * time.Minute)
	want("after its host has a new key", "old-key", "Needs the new key of web-1")
	e.settle(nil)
	want("with the new key", "connected", "Connected")

	e = newEnv(t)
	e.up("web-1", "web-2")
	e.clock.Advance(time.Hour)
	e.run("device.add", phone("web-1"))
	e.pass()
	e.held("web-1").since = map[string]time.Time{e.device("phone").PublicKey: e.clock.Now()}
	e.pass()
	want("in use between two passes", "connected", "Connected")
	e.held("web-1").since = nil
	e.clock.Advance(3 * time.Hour)
	e.pass()
	want("after a restart of its host", "seen", "Last seen 3 h ago")
}

func TestUndo(t *testing.T) {
	e := newEnv(t)
	e.create("web-1", "web-2")
	e.settle(nil)
	e.run("device.add", phone("web-1", "web-2"))
	undone := func(v core.ChangeView) {
		e.Helper()
		if v = e.undo(v); v.State != core.StateReverted {
			t.Fatalf("the undo ended %s, %+v", v.State, v.Error)
		}
	}
	refused := func(v core.ChangeView, code errcode.Code, text string) {
		e.Helper()
		_, err := e.engine.Undo(t.Context(), admin, v.ID, nil)
		e.refused(err, code, text)
	}

	was := e.office()
	update := e.run("network.update", mesh.NetworkUpdateInput{Network: "office", HostsOpen: no(), DevicesOpen: yes(), MTU: 1300})
	if n := e.office().Network; n.HostsOpen || !n.DevicesOpen || n.MTU != 1300 {
		t.Errorf("after the change the network is %+v", n)
	}
	undone(update)
	e.clock.Advance(time.Hour)
	moved := e.run("host.update", mesh.HostUpdateInput{Network: "office", HostID: "web-1", Endpoint: "none"})
	if m := e.member("web-1"); m.Endpoint != "" || e.device("phone").Hosts[0].Why != "web-1 has no address a device can reach" {
		t.Errorf("after the change the host is %+v", m)
	}
	undone(moved)
	removed := e.run("device.remove", mesh.DeviceRemoveInput{Network: "office", Name: "phone"})
	undone(removed)
	e.clock.StepBack(time.Hour)
	if is := e.office(); fmt.Sprintf("%+v", is) != fmt.Sprintf("%+v", was) && short(is) != short(was) {
		t.Errorf("after the undos the network is\n%s\nand was\n%s", short(is), short(was))
	}

	// The rows are gone, and one of its hosts has left.
	removed = e.run("device.remove", mesh.DeviceRemoveInput{Network: "office", Name: "phone"})
	key := e.column(`SELECT public_key FROM wireguard_devices`)
	e.sql(`DELETE FROM wireguard_devices`)
	e.run("host.remove", mesh.HostRemoveInput{Network: "office", HostID: "web-2"})
	undone(removed)
	if got := e.device("phone"); got.PublicKey != key || got.Address != "10.83.7.129" || len(got.Hosts) != 1 || got.Hosts[0].Host != "web-1" {
		t.Errorf("the device is back as %+v", got)
	}

	removed = e.run("device.remove", mesh.DeviceRemoveInput{Network: "office", Name: "phone"})
	e.sql(`DELETE FROM wireguard_devices`)
	e.run("device.add", phone("web-1"))
	refused(removed, errcode.WireGuardNameInUse, "the name of phone belongs to another device now")
	e.sql(`DELETE FROM wireguard_devices`)
	laptop := phone("web-1")
	laptop.Name = "laptop"
	e.run("device.add", laptop)
	e.sql(`UPDATE wireguard_devices SET address = '10.83.7.129'`)
	refused(removed, errcode.WireGuardNameInUse, "the address of phone belongs to laptop now")
	e.sql(`UPDATE wireguard_devices SET public_key = ?`, key)
	refused(removed, errcode.WireGuardNameInUse, "the key of phone belongs to laptop now")

	// An undo may not cut an agent off either.
	e.run("host.add", mesh.HostAddInput{Network: "office", HostID: "web-2"})
	e.run("network.update", mesh.NetworkUpdateInput{Network: "office", HostsOpen: no()})
	opened := e.run("network.update", mesh.NetworkUpdateInput{Network: "office", HostsOpen: yes()})
	e.sessions["web-2"] = netip.MustParseAddr(e.member("web-2").Address)
	refused(opened, errcode.WireGuardAgentPath, cutOff)

	// Nor the way of the person who asks for it to the panel.
	e.sessions["web-2"] = netip.MustParseAddr("203.0.113.2")
	e.run("host.add", mesh.HostAddInput{Network: "office", HostID: "ctl"})
	e.settle(nil)
	let := e.run("network.update", mesh.NetworkUpdateInput{Network: "office", DevicesOpen: yes()})
	tablet := phone("ctl")
	tablet.Name = "tablet"
	e.run("device.add", tablet)
	from := e.device("tablet").Address
	ctx := core.WithClientPeer(t.Context(), core.Peer{Addr: netip.MustParseAddr(from)})
	_, err := e.engine.Undo(ctx, admin, let.ID, nil)
	e.refused(err, errcode.UndoConflict, "you use the panel from "+from+", through this network, and this undo ends that. Change the settings of office instead: there you can override it")
	undone(let)

	// What the other actions undo is another action, which says so.
	for action, by := range map[string]string{"network.create": "network.delete", "host.add": "host.remove", "host.remove": "host.add", "device.add": "device.remove"} {
		for _, a := range controller.Actions() {
			if a.Spec.Name == "wireguard."+action && a.Spec.CompensatedBy != "wireguard."+by {
				t.Errorf("%s is undone by %q, want %s", action, a.Spec.CompensatedBy, by)
			}
		}
	}
}

func short(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestTwice(t *testing.T) {
	e := newEnv(t)
	e.create("web-1", "web-2")
	e.settle(nil)
	e.run("device.add", phone("web-1"))
	_, err := e.plan("network.create", office("web-3"))
	e.refused(err, errcode.InvalidInput, "/name there is a network office already", "/range 10.83.7.0/24 overlaps the network office")
	_, err = e.plan("host.add", mesh.HostAddInput{Network: "office", HostID: "web-1"})
	e.refused(err, errcode.InvalidInput, "/hostId web-1 is in this network already")
	_, err = e.plan("device.add", phone("web-1"))
	e.refused(err, errcode.WireGuardNameInUse, "/name there is a device phone in the network office already")

	nothing := func(action string, in any) {
		e.Helper()
		if p := e.planned(action, in); len(p.Diff) != 0 {
			t.Errorf("a second %s plans %q", action, lines(p))
		}
		e.run(action, in)
	}
	nothing("network.update", mesh.NetworkUpdateInput{Network: "office", HostsOpen: yes()})
	nothing("host.update", mesh.HostUpdateInput{Network: "office", HostID: "web-1", Endpoint: "203.0.113.1"})
	sync := mesh.HostSyncInput{Network: "office", HostID: "web-1"}
	e.settle(func(_ string, o *controller.Observation) { o.Status = nil })
	e.sql(`UPDATE wireguard_members SET push_error = json_object('code', 'wireguard.port_in_use', 'detail', '51820/udp is in use by dnsmasq', 'count', 1, 'retryAt', ?)`,
		t0.Add(time.Hour).Format(time.RFC3339))
	if m := e.member("web-1"); m.State != "refused" || m.Detail != "51820/udp is in use by dnsmasq" || !m.RetryAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("a host that refused is %+v", m)
	}
	e.run("host.sync", sync)
	if m := e.member("web-1"); m.State == "refused" || m.RetryAt != nil {
		t.Errorf("after another try the host is %+v", m)
	}
	nothing("host.sync", sync)

	const other = "01KDHMZ8N0Q6M5R2V7T9X3W4YZ"
	stray := mesh.HostClearInput{Network: other, HostID: "web-3"}
	_, err = e.plan("host.clear", stray)
	e.refused(err, errcode.NotFound, "web-3 does not hold this network")
	e.hosts["web-3"].check.Networks = []mesh.HeldNetwork{{Network: other, Name: "lab"}}
	e.clock.Advance(10 * time.Minute)
	e.says(e.planned("host.clear", stray), "- web-3: wg-lab of the network lab, which is no part of this fleet, and its firewall rules")
	e.run("host.clear", stray)
	nothing("host.clear", stray)
	if got := e.column(`SELECT name || ' ' || host_id FROM wireguard_removals WHERE network_id = ?`, other); got != "lab web-3" {
		t.Errorf("web-3 has to drop %q", got)
	}

	remove := mesh.DeviceRemoveInput{Network: "office", Name: "phone"}
	e.run("device.remove", remove)
	_, err = e.plan("device.remove", remove)
	e.refused(err, errcode.NotFound, "phone is being removed already")
	e.run("host.remove", mesh.HostRemoveInput{Network: "office", HostID: "web-2"})
	_, err = e.plan("host.remove", mesh.HostRemoveInput{Network: "office", HostID: "web-2"})
	e.refused(err, errcode.NotFound, "web-2 is not in the network office")
	e.run("network.delete", mesh.NetworkDeleteInput{Network: "office"})
	_, err = e.plan("network.delete", mesh.NetworkDeleteInput{Network: "office"})
	e.refused(err, errcode.NotFound, "there is no network office")
}

func TestHostDeleted(t *testing.T) {
	e := newEnv(t)
	e.up("web-1", "web-2")
	e.run("device.add", phone("web-1"))
	laptop := phone("web-1", "web-2")
	laptop.Name = "laptop"
	e.run("device.add", laptop)
	e.pass()
	e.knows("web-2", "web-1", "laptop")
	e.sql(`INSERT INTO wireguard_removals (host_id, network_id, name, created_at) VALUES ('web-1', 'x', 'lab', 0)`)
	in := core.HostIDInput{HostID: "web-1"}
	p := e.planned("core.host.revoke", in)
	e.says(p, "  it is cut out of the WireGuard network office within a minute; laptop and phone reach it no longer")
	e.sql(`UPDATE core_hosts SET state = 'revoked' WHERE id = 'web-1'`)
	p = e.planned("core.host.delete", in)
	e.says(p, "  it leaves the WireGuard network office, and phone goes with it")
	if _, err := e.apply(p); err != nil {
		t.Fatal(err)
	}
	got := e.office()
	if len(got.Members) != 1 || got.Members[0].Host != "web-2" || len(got.Devices) != 1 || got.Devices[0].Name != "laptop" || len(got.Devices[0].Hosts) != 1 {
		t.Errorf("without web-1 the network is %s", short(got))
	}
	if left := e.column(`SELECT host_id FROM wireguard_removals`); left != "" {
		t.Errorf("%s still has to drop a network", left)
	}
	e.changed("without web-1", e.pass(), "web-2 apply")
	e.knows("web-2", "laptop")
}

func TestHostGet(t *testing.T) {
	e := newEnv(t)
	e.create("web-1", "web-2")
	e.settle(nil)
	id := e.column(`SELECT id FROM wireguard_networks`)
	const other = "01KDHMZ8N0Q6M5R2V7T9X3W4YZ"
	address := netip.MustParsePrefix("10.83.7.9/24")
	e.hosts["web-1"].status = mesh.HostStatus{
		Networks: []mesh.NetworkStatus{{Network: id, Name: "office", Address: address}, {Network: other, Name: "office", Address: address}, {Network: "x", Name: "no id"},
			{Network: "01KDHMZ8N0Q6M5R2V7T9X3W4YX", Name: "nowhere"}},
		Unmanaged: []mesh.Unmanaged{{Interface: "wg0", Port: 51821, Peers: 3}, {Interface: strings.Repeat("x", 1000)}, {Interface: ""}}}
	in := mesh.HostGetInput{HostID: "web-1"}
	got := get[mesh.HostDetails](e, "host.get", in)
	if len(got.Networks) != 1 || got.Networks[0].Network != id || got.Networks[0].Range != "10.83.7.0/24" || got.Networks[0].State != "current" || len(got.Networks[0].Peers) != 1 ||
		got.Networks[0].Peers[0].State != "connected" {
		t.Errorf("the networks of the host are %s", short(got.Networks))
	}
	if want := (mesh.UnknownNetwork{Network: other, Name: "office", Range: "10.83.7.0/24"}); !slices.Equal(got.Others, []mesh.UnknownNetwork{want}) || len(got.Unmanaged) != 1 || got.Unread != "" {
		t.Errorf("beside them it holds %s", short(got))
	}
	for want, err := range map[string]error{
		"web-1 is offline":                         errcode.New(errcode.HostOffline, "host is offline"),
		"The agent of web-1 is too old":            errcode.New(errcode.HostVersionUnsupported, "agent version 0.1.0 is outside the support window"),
		"web-1 does not answer: lock sync is held": errcode.New(errcode.LockHeld, "lock sync is held"),
	} {
		e.hosts["web-1"].fails = err
		if got := get[mesh.HostDetails](e, "host.get", in); got.Unread != want || len(got.Networks) != 1 || len(got.Others) != 0 {
			t.Errorf("after %v the tab of the host has %s, want %q", err, short(got), want)
		}
	}
}

func TestSuggestMTU(t *testing.T) {
	e := newEnv(t)
	e.create("web-1", "web-2")
	e.settle(nil)
	if got := e.member("web-1").SuggestMTU; got != 0 {
		t.Errorf("an MTU of %d is offered without need", got)
	}
	e.settle(func(_ string, o *controller.Observation) {
		o.Status = &mesh.NetworkStatus{PathMTU: 1450}
	})
	if got := e.member("web-1").SuggestMTU; got != 1370 {
		t.Errorf("for a path of 1450 an MTU of %d is offered, want 1370", got)
	}
}

func TestSuggestEndpoint(t *testing.T) {
	e := newEnv(t)
	e.create("web-1", "web-2", "web-3")
	sees := func(at map[string]string) string {
		e.Helper()
		e.settle(func(host string, o *controller.Observation) {
			o.Peers = []controller.ObservedPeer{}
			for _, other := range []string{"web-1", "web-2", "web-3"} {
				if other != host {
					p := controller.ObservedPeer{PublicKey: controller.Key(other), Handshake: e.clock.Now().Add(-time.Minute).Unix()}
					if other == "web-1" && at[host] != "" {
						p.Endpoint = netip.MustParseAddrPort(at[host])
					}
					o.Peers = append(o.Peers, p)
				}
			}
		})
		return e.member("web-1").SuggestEndpoint
	}
	for _, tt := range []struct {
		web2, web3, want string
	}{
		{"198.51.100.9:51820", "198.51.100.9:51820", "198.51.100.9:51820"},
		{"198.51.100.9:51820", "", "198.51.100.9:51820"},
		{"198.51.100.9:51820", "203.0.113.1:51820", ""},  // web-3 reaches it at its address
		{"198.51.100.9:49152", "198.51.100.9:49152", ""}, // the router has changed the port
		{"203.0.113.3:51820", "203.0.113.3:51820", ""},   // the address and port of web-3
	} {
		if got := sees(map[string]string{"web-2": tt.web2, "web-3": tt.web3}); got != tt.want {
			t.Errorf("reached at %q and %q, web-1 is offered %q, want %q", tt.web2, tt.web3, got, tt.want)
		}
	}
}
