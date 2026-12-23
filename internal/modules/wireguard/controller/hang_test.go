package controller_test

import (
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/controller"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// TestHangingHost: a host that answers what it holds, and hangs in every
// change, holds up nobody but itself.
func TestHangingHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		for i := range 5 {
			in := office("web-1")
			in.Name, in.Range = fmt.Sprintf("n%d", i), fmt.Sprintf("10.90.%d.0/24", i)
			e.run("network.create", in)
		}
		e.create("web-2", "web-3")
		e.hosts["web-1"].takes = time.Hour
		began := time.Now()
		e.pass()
		if took := time.Since(began); took > 15*time.Second {
			t.Errorf("the pass took %s", took)
		}
		e.knows("web-2", "web-3")
		e.knows("web-3", "web-2")

		// It is told once in a pass, and its deadline counts as a refusal, of the
		// rules as of the interface.
		var hung []int
		for range 14 {
			e.pass()
			time.Sleep(time.Minute)
			synctest.Wait()
			hung = append(hung, e.hosts["web-1"].begun)
		}
		if want := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 10, 10, 10, 10}; !slices.Equal(hung, want) {
			t.Errorf("web-1 of 5 networks has hung %d times, want %d", hung, want)
		}
		m := get[mesh.NetworkDetails](e, "network.get", mesh.NetworkGetInput{Network: "n0"}).Members[0]
		if m.State != "refused" || m.Detail != "it did not answer within a minute" || m.RetryAt == nil {
			t.Errorf("web-1 is %+v", m)
		}
		e.hosts["web-1"].takes = 0
		e.clock.Advance(time.Hour)
		e.pass()
		if got := len(e.hosts["web-1"].networks); got != 5 {
			t.Errorf("an hour later web-1 has %d networks", got)
		}
	})
}

// TestSlowHost: the service comes back at once for a slow host that has taken
// its change, because others wait for its key, and not for one that failed for
// a reason that passes.
func TestSlowHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.create("web-1", "web-2")
		slow := e.hosts["web-1"]
		slow.takes = 20 * time.Second
		slow.refuses = func(string) error { return errcode.New(errcode.LockHeld, "lock wireguard is held") }
		go func() { _ = controller.Run(t.Context()) }()
		time.Sleep(time.Hour)
		synctest.Wait()
		if slow.begun != 2 { // its rules and its interface
			t.Errorf("a host that is busy was asked for %d changes before the next pass", slow.begun)
		}
		slow.refuses = nil
		e.clock.Advance(time.Minute)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		e.knows("web-1", "web-2")
		e.knows("web-2", "web-1")
	})
}

// TestRemovalDuringPass: a lost phone is cut off at once, also while the
// service still waits for a host of another network.
func TestRemovalDuringPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.up("web-1", "web-2")
		e.run("device.add", phone("web-1", "web-2"))
		e.pass()
		e.knows("web-1", "web-2", "phone")
		lab := office("web-3")
		lab.Name, lab.Range = "lab", "10.84.0.0/24"
		e.hosts["web-3"].takes = time.Hour
		e.run("network.create", lab)

		go func() { _ = controller.Run(t.Context()) }()
		synctest.Wait()
		if e.hosts["web-3"].begun != 1 {
			t.Fatal("web-3 does not hang")
		}
		began := time.Now()
		e.run("device.remove", mesh.DeviceRemoveInput{Network: "office", Name: "phone"})
		synctest.Wait()
		e.knows("web-1", "web-2")
		e.knows("web-2", "web-1")
		if took := time.Since(began); took > 0 {
			t.Errorf("that took %s", took)
		}
	})
}
