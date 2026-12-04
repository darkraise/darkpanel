//go:build harness

package harness

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// xfsRootBuild copies the root filesystem of the cloud image $1 into a new
// xfs filesystem in the copy $2, working in $3: libguestfs tars the ext4
// root out and back in, /etc/fstab and the kernel root= name the new UUID,
// and the initramfs gains the xfs module. Task 1's probe showed it builds in
// about a minute on an ubuntu-24.04 runner and boots in about 15 s.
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

// XfsRootImage returns an xfs-root copy of the qcow2 image src, whose
// SHA-256 is sum, built once into cache as <sum>-xfs.qcow2. It needs
// libguestfs, whose xfsprogs must match the guest's: the runner's release.
func XfsRootImage(ctx context.Context, src, sum, cache string) (string, error) {
	out := filepath.Join(cache, sum+"-xfs.qcow2")
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}
	work, err := os.MkdirTemp(cache, "xfs-build-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(work) }()
	img := filepath.Join(work, "root.qcow2")
	if b, err := exec.CommandContext(ctx, "bash", "-c", xfsRootBuild, "xfs-root-build", src, img, work).CombinedOutput(); err != nil { //nolint:gosec // G204: the harness's own build script
		return "", fmt.Errorf("harness: build an xfs root from %s: %w\n%s", src, err, b)
	}
	if err := os.Rename(img, out); err != nil {
		return "", err
	}
	return out, nil
}
