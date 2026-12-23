package firewall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// ufwLock is the file that ufw keeps locked while one of its commands runs.
const ufwLock = "/run/ufw.lock"

// lockUFW waits until no ufw command runs and keeps the next one waiting until
// release. Under it Darkpanel may read, edit and write UFW's rule files without
// losing a rule that somebody else adds, as ufw itself may. ufw takes a record lock
// of its process; that of an open file excludes it as well, and does not go when
// something else in this process closes the file.
func (f fw) lockUFW(ctx context.Context) (release func(), err error) {
	file, err := os.OpenFile(f.hostPath(ufwLock), os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600) //nolint:gosec // G304: ufw's own lock
	if err != nil {
		return nil, fmt.Errorf("firewall: open ufw's lock: %w", err)
	}
	release = func() { _ = file.Close() }
	for {
		err := unix.FcntlFlock(file.Fd(), unix.F_OFD_SETLK, &unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart})
		if err == nil {
			return release, nil
		}
		if !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EACCES) {
			release()
			return nil, fmt.Errorf("firewall: take ufw's lock: %w", err)
		}
		select {
		case <-ctx.Done():
			release()
			return nil, fmt.Errorf("firewall: another ufw command holds %s: %w", ufwLock, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}
