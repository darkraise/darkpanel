package platform

import (
	"testing"

	"golang.org/x/sys/unix"
)

// A filesystem with 5 of 100 blocks kept for root is full at 95.
func TestDiskUseLeavesTheReserveOut(t *testing.T) {
	for _, c := range []struct{ free, avail, used, available uint64 }{
		{60, 55, 40 * 4096, 55 * 4096},
		{5, 0, 95 * 4096, 0},
		{2, 0, 98 * 4096, 0},
	} {
		used, available := diskUse(&unix.Statfs_t{Bsize: 4096, Blocks: 100, Bfree: c.free, Bavail: c.avail})
		if used != c.used || available != c.available {
			t.Errorf("%d blocks free: used %d, available %d; want %d and %d", c.free, used, available, c.used, c.available)
		}
	}
}
