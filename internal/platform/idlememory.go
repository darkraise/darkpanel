package platform

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// releaseEvery is how often KeepSmall gives memory back: as often as Go
// collects the heap of a process that allocates little.
const releaseEvery = 2 * time.Minute

// KeepSmall gives the memory that a service no longer uses back to the kernel
// until ctx ends. A start, and every action that runs once in a while, touches
// most of the binary and leaves a heap of garbage, and a host with memory to
// spare takes neither away: an idle agent held about twice the pages of
// the binary that it uses (TestFootprint).
func KeepSmall(ctx context.Context, log *slog.Logger) {
	t := time.NewTicker(releaseEvery)
	defer t.Stop()
	for first := true; ; first = false {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := releaseMemory(); err != nil {
			log.Warn("The service may use more memory than it needs.", "error", err)
			return
		}
		if !first {
			continue
		}
		if err := cacheAnew("/proc/self/exe"); err != nil {
			log.Warn("The service may use more memory than it needs.", "error", err)
		}
	}
}

// cacheAnew drops what the kernel has cached of the file at path, but for the
// pages that are mapped now or not yet on disk. The cache holds a file that was
// written in large pieces in such pieces, and since 2025 a kernel maps a whole one
// at each page fault: most of the binary, on a host where it was just installed.
// What page faults read in again is in small ones.
func cacheAnew(path string) error {
	f, err := os.Open(path) //nolint:gosec // G304: the caller names the running program
	if err != nil {
		return fmt.Errorf("platform: cache the program anew: %w", err)
	}
	defer func() { _ = f.Close() }()
	if err := unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED); err != nil {
		return fmt.Errorf("platform: cache the program anew: %w", err)
	}
	return nil
}

// releaseMemory returns the free heap to the kernel and unmaps the pages of
// the binary. Those stay in the kernel's file cache while it has room, so a
// page still in use comes back at the cost of a page fault.
func releaseMemory() error {
	debug.FreeOSMemory()
	f, err := os.Open("/proc/self/smaps")
	if err != nil {
		return fmt.Errorf("platform: read the memory map: %w", err)
	}
	defer func() { _ = f.Close() }()
	ranges, err := unwrittenFiles(f)
	if err != nil {
		return fmt.Errorf("platform: read the memory map: %w", err)
	}
	for _, r := range ranges {
		if _, _, errno := unix.Syscall(unix.SYS_MADVISE, r.start, r.end-r.start, unix.MADV_DONTNEED); errno != 0 {
			return fmt.Errorf("platform: release %x-%x: %w", r.start, r.end, errno)
		}
	}
	return nil
}

type addrRange struct{ start, end uintptr }

// unwrittenFiles returns the private read-only mappings of files in smaps, a
// /proc/<pid>/smaps, that hold no written page. The kernel reads a dropped page
// from the file again, so a written one would lose its content; a dynamically
// linked program has some in read-only mappings, which its loader relocated.
func unwrittenFiles(smaps io.Reader) ([]addrRange, error) {
	var out []addrRange
	candidate := false
	lines := bufio.NewScanner(smaps)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 3 {
			continue
		}
		if key, ok := strings.CutSuffix(fields[0], ":"); ok {
			if candidate && (key == "Anonymous" || key == "Swap") && fields[1] != "0" {
				out, candidate = out[:len(out)-1], false
			}
			continue
		}
		if len(fields) < 5 {
			continue
		}
		perms, inode := fields[1], fields[4]
		if candidate = inode != "0" && (perms == "r--p" || perms == "r-xp"); !candidate {
			continue
		}
		var r addrRange
		if _, err := fmt.Sscanf(fields[0], "%x-%x", &r.start, &r.end); err != nil {
			return nil, fmt.Errorf("mapping %q: %w", fields[0], err)
		}
		out = append(out, r)
	}
	return out, lines.Err()
}
