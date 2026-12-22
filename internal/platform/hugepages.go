package platform

import (
	"fmt"
	"sync"

	"golang.org/x/sys/unix"
)

// DisableHugePages asks the kernel to back this process with 4 KiB pages only.
// Go returns freed heap page by page, and a kernel that gives every process
// transparent huge pages, as Debian's does, fills each 2 MiB region that still
// has a page in use up again: tens of megabytes for an idle service
// (TestFootprint). Go's own disablethp works only from the environment, which
// an update of an installed host does not change.
func DisableHugePages() error {
	if err := unix.Prctl(unix.PR_SET_THP_DISABLE, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("platform: disable huge pages: %w", err)
	}
	return nil
}

var hugePagesMu sync.Mutex

// withHugePages runs start, which starts a program, with DisableHugePages
// lifted: a child inherits the setting through fork and exec, and one that
// outlives the call must run as the host is configured.
func withHugePages(start func() error) error {
	hugePagesMu.Lock()
	defer hugePagesMu.Unlock()
	if off, err := unix.PrctlRetInt(unix.PR_GET_THP_DISABLE, 0, 0, 0, 0); err != nil || off == 0 {
		return start()
	}
	if err := unix.Prctl(unix.PR_SET_THP_DISABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("platform: allow huge pages: %w", err)
	}
	// A setting that does not come back costs memory and nothing else.
	defer func() { _ = DisableHugePages() }()
	return start()
}
