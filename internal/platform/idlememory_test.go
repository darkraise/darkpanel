package platform

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

// residentFiles is how much memory the pages of files take in this process, in kB.
func residentFiles(t *testing.T) int {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^RssFile:\s*(\d+) kB$`).FindSubmatch(status)
	if m == nil {
		t.Fatal("/proc/self/status has no RssFile")
	}
	kb, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return kb
}

func TestKeepSmall(t *testing.T) {
	f, err := os.Open("/proc/self/smaps")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	ranges, err := unwrittenFiles(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range ranges {
		if _, _, errno := unix.Syscall(unix.SYS_MADVISE, r.start, r.end-r.start, unix.MADV_POPULATE_READ); errno != 0 {
			t.Skipf("this kernel does not read a mapping in: %v", errno)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			KeepSmall(ctx, slog.New(slog.DiscardHandler))
		}()
		before := residentFiles(t)
		time.Sleep(releaseEvery + time.Second)
		synctest.Wait()
		if after := residentFiles(t); after > before*2/3 {
			t.Errorf("%d kB of files are resident after a release, %d kB before", after, before)
		}
		cancel()
		<-ended
	})
}

// A kernel that maps as much of a file at a time as it cached at a time maps nearly all of a
// program that was written in large pieces, however little of it runs.
func TestCacheInSmallPieces(t *testing.T) {
	const size, piece, apart = 32 << 20, 1 << 20, 512 << 10
	path := filepath.Join(t.TempDir(), "program")
	f, err := os.Create(path) //nolint:gosec // G304: the test makes it
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for range size / piece {
		if _, err := f.Write(bytes.Repeat([]byte{1}, piece)); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	mapped := func() int {
		data, err := unix.Mmap(int(f.Fd()), 0, size, unix.PROT_READ, unix.MAP_PRIVATE)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = unix.Munmap(data) }()
		before, sum := residentFiles(t), byte(0)
		for at := 0; at < size; at += apart {
			sum += data[at]
		}
		if sum != size/apart {
			t.Fatalf("the file reads as %d, want %d", sum, size/apart)
		}
		return residentFiles(t) - before
	}
	before := mapped()
	if err := cacheAnew(path); err != nil {
		t.Fatal(err)
	}
	if after := mapped(); after > size/4/1024 {
		t.Errorf("a look at %d places maps %d kB, %d kB before", size/apart, after, before)
	}
}

func TestUnwrittenFiles(t *testing.T) {
	const smaps = `00400000-01c18000 r-xp 00000000 08:01 1234                               /usr/local/bin/dark panel
Size:              24672 kB
Rss:               20824 kB
Anonymous:             0 kB
AnonHugePages:         0 kB
Swap:                  0 kB
SwapPss:               0 kB
VmFlags: rd ex mr mw me
01c18000-03396000 r--p 018a6000 08:01 1234                               /usr/local/bin/dark panel
Anonymous:             0 kB
Swap:                  0 kB
03396000-03431000 rw-p 03025000 08:01 1234                               /usr/local/bin/dark panel
Anonymous:             0 kB
Swap:                  0 kB
c000000000-c000800000 rw-p 00000000 00:00 0                              [anon: Go: heap]
Anonymous:          8192 kB
7f0000000000-7f0000004000 r--p 001e0000 08:01 99                         /usr/lib/x86_64-linux-gnu/libc.so.6
Anonymous:            16 kB
Swap:                  0 kB
7f0000004000-7f0000008000 r--p 001e4000 08:01 99                         /usr/lib/x86_64-linux-gnu/libc.so.6
Anonymous:             0 kB
Swap:                 16 kB
7f0000010000-7f0000018000 r--s 00000000 08:01 77                         /var/lib/darkpanel/agent/agent.db-shm
Anonymous:             0 kB
7ffd00000000-7ffd00002000 r-xp 00000000 00:00 0                          [vdso]
Anonymous:             0 kB
`
	got, err := unwrittenFiles(strings.NewReader(smaps))
	if err != nil {
		t.Fatal(err)
	}
	if want := []addrRange{{0x400000, 0x1c18000}, {0x1c18000, 0x3396000}}; !slices.Equal(got, want) {
		t.Errorf("unwrittenFiles = %x, want %x", got, want)
	}
}
