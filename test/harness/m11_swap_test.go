//go:build harness

package harness

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/test/harness/vm"
)

// m11XfsDeadline bounds TestM11SwapOnXfs: the image build, one lab and a
// reboot.
const m11XfsDeadline = 30 * time.Minute

// TestM11SwapOnXfs runs the swap file's create, resize and remove through
// the tuning actions on an agent whose root is xfs, across a reboot. The
// workflow's vm-m11-xfs job selects it with -os ubuntu-24.04, -m2 and -m11.
func TestM11SwapOnXfs(t *testing.T) {
	if *osFlag == "" || *m2Flag == "" || !*m11Flag {
		t.Skip("no -os, -m2 or -m11 given: the VM tests run in .github/workflows/harness.yml")
	}
	onlyOn(t, "ubuntu-24.04")
	ctx, cancel := context.WithTimeout(context.Background(), m11XfsDeadline)
	t.Cleanup(cancel)
	lab := NewLab(t)
	o, targetImg, scannerImg := harnessImages(ctx, t)
	start := time.Now()
	xfsImg, err := XfsRootImage(ctx, targetImg, o.Image.SHA256, filepath.Dir(targetImg))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the xfs-root image is ready after %s", time.Since(start).Round(time.Second))
	key, err := vm.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	cfgs := m5Configs(lab, o, targetImg, scannerImg, key)
	agent := lab.VMName("agent")
	for i := range cfgs {
		if cfgs[i].Name == agent {
			cfgs[i].Image = xfsImg
		}
	}
	vms := lab.Boot(ctx, t, cfgs)
	f := &fleet{os: o, controller: vms[0], agent: vms[1], scanner: vms[2]}
	serveReleases(ctx, t, f)
	scenarioInstall(ctx, t, f)
	r := &m11Run{ctx: ctx, f: f}
	if fs := r.state(t, f.agent, "findmnt -no FSTYPE /"); fs != "xfs" {
		t.Fatalf("the agent's root is %q, want xfs", fs)
	}
	r.waitUsable(t, "tuning")
	r.swapCycle(t)
}
