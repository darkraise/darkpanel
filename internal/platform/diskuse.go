package platform

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// DiskUse is what the filesystem at path holds and what an ordinary user can
// still write to it, in bytes. As df's percentage, used/(used+available) is
// 100 when that user finds it full: the reserve that ext4 keeps for root is in
// neither.
func DiskUse(path string) (used, available uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, fmt.Errorf("statfs %s: %w", path, err)
	}
	used, available = diskUse(&st)
	return used, available, nil
}

func diskUse(st *unix.Statfs_t) (used, available uint64) {
	bsize := uint64(st.Bsize) //nolint:gosec // G115: the kernel reports a positive block size
	return (st.Blocks - st.Bfree) * bsize, st.Bavail * bsize
}
