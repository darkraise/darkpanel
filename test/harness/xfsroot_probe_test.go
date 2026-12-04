//go:build harness

package harness

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/test/harness/vm"
)

// xfsProbeDeadline stays under the -timeout of the vm-xfs step, so the lab's
// cleanups run before go test kills the binary.
const xfsProbeDeadline = 30 * time.Minute

// xfsRootBuild turns a copy of an Ubuntu cloud image ($1) into $2 with an
// xfs root filesystem, using $3 as scratch space. The root partition keeps
// its place and size; its files go through a tar archive with numeric owners,
// extended attributes and ACLs. /etc/fstab names the new UUID before
// virt-customize runs, since it mounts the guest by its fstab. The initrdless
// PARTUUID boot is removed, since the kernel loads xfs from the initramfs,
// and grub.cfg names the new UUID. A root without a /boot partition also gets
// a grub core image that reads xfs.
const xfsRootBuild = `set -euo pipefail
src=$1 out=$2 work=$3
cp --sparse=always "$src" "$out"
dev=$(guestfish --ro -a "$out" run : findfs-label cloudimg-rootfs)
guestfish --rw -a "$out" <<EOF
run
mount $dev /
tar-out / $work/root.tar numericowner:true xattrs:true acls:true
umount /
mkfs xfs $dev
mount $dev /
tar-in $work/root.tar / xattrs:true acls:true
EOF
rm -f "$work/root.tar"
uuid=$(guestfish --ro -a "$out" run : vfs-uuid "$dev")
guestfish --ro -a "$out" run : mount-ro "$dev" / : download /etc/fstab "$work/fstab"
perl -pi -e "s{^\S+(\s+/\s+)ext4\s+\S+}{UUID=$uuid\${1}xfs defaults}" "$work/fstab"
guestfish --rw -a "$out" run : mount "$dev" / : upload "$work/fstab" /etc/fstab
virt-customize -a "$out" --no-network \
  --delete /etc/default/grub.d/40-force-partuuid.cfg \
  --run-command "echo xfs >> /etc/initramfs-tools/modules && update-initramfs -u -k all && update-grub && sed -i -E '/^[[:space:]]*linux/ s#[[:space:]]root=[^ ]+# root=UUID=$uuid#' /boot/grub/grub.cfg && (mountpoint -q /boot || grub-install --target=i386-pc /dev/sda)"
echo "root $dev uuid $uuid"
guestfish --ro -a "$out" -i <<'EOF'
cat /etc/fstab
EOF
`

// m11Probe logs out under label, each line prefixed M11PROBE: so the job log
// can be searched for every probe line.
func m11Probe(t *testing.T, label, out string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		t.Logf("M11PROBE: %s: %s", label, line)
	}
}

// TestXfsRootProbe builds an xfs-root copy of the pinned ubuntu-24.04 image
// on the runner, whose libguestfs and xfsprogs match that guest, boots it,
// and checks that the root is xfs and takes a swap file: the swap scenarios
// on an xfs root need such an image.
func TestXfsRootProbe(t *testing.T) {
	if *osFlag == "" || !*m11Flag {
		t.Skip("no -os or -m11 given: the VM tests run in .github/workflows/harness.yml")
	}
	onlyOn(t, "ubuntu-24.04")
	ctx, cancel := context.WithTimeout(context.Background(), xfsProbeDeadline)
	t.Cleanup(cancel)
	lab := NewLab(t)
	_, img, _ := harnessImages(ctx, t)
	work := filepath.Join(lab.Dir, "xfs-build")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	xfsImg := filepath.Join(work, "ubuntu-24.04-xfs.qcow2")
	start := time.Now()
	out, err := exec.CommandContext(ctx, "bash", "-c", xfsRootBuild, "xfs-root-build", img, xfsImg, work).CombinedOutput() //nolint:gosec // G204: the harness's own build script
	m11Probe(t, "xfs build", string(out))
	if err != nil {
		t.Fatalf("M11PROBE: xfs build failed after %s: %v", time.Since(start).Round(time.Second), err)
	}
	t.Logf("M11PROBE: xfs build took %s", time.Since(start).Round(time.Second))

	key, err := vm.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	h := lab.Boot(ctx, t, []vm.Config{{
		Name: lab.VMName("xfs"), Image: xfsImg, MemoryMiB: 2048, CPUs: 2,
		MgmtMAC: lab.MAC(NICMgmt, 11), InetMAC: lab.MAC(NICInet, 11), InetAddrs: lab.InetAddrs(11),
		McastPort: lab.McastPort, Key: key,
		Provision: scriptHeader,
	}})[0]
	t.Logf("M11PROBE: xfs boot took %s", time.Since(start).Round(time.Second))
	root := func(cmd string) (string, error) {
		t.Helper()
		s, err := h.Run(ctx, "sudo bash -c "+m3Quote(cmd))
		m11Probe(t, cmd, s)
		return s, err
	}
	_, _ = root("cat /proc/cmdline; findmnt /; df -h /")
	fstype, err := root("findmnt -no FSTYPE /")
	if err != nil || strings.TrimSpace(fstype) != "xfs" {
		t.Fatalf("root filesystem = %q, %v; want xfs", strings.TrimSpace(fstype), err)
	}
	if _, err := root("fallocate -l 256M /probe.swap && chmod 600 /probe.swap && mkswap /probe.swap && swapon /probe.swap && swapon --show"); err != nil {
		t.Fatalf("swap file on the xfs root: %v", err)
	}
	t.Log("M11PROBE: xfs root and swap file ok")
}
