package platform

import (
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// ToolsDir holds the downloaded tools, each as <name>-<version>.
const ToolsDir = "/var/lib/darkpanel/tools"

// ToolDownloadTimeout bounds the download of one tool.
const ToolDownloadTimeout = 10 * time.Minute

const (
	toolMaxAsset  = 64 << 20
	toolMaxBinary = 128 << 20
	toolLockPoll  = 100 * time.Millisecond
)

// Tools installs pinned tools into Dir on first use. One Tools serialises
// its own callers; the lock file in Dir serialises separate processes, such
// as the agent and a backup run.
type Tools struct {
	Dir    string
	Pins   map[string]ToolPin
	Client *http.Client
	Arch   string // GOARCH of the assets to fetch

	mu sync.Mutex
}

// NewTools is the agent's Tools: ToolPins into ToolsDir.
func NewTools() *Tools {
	return &Tools{Dir: ToolsDir, Pins: ToolPins, Client: http.DefaultClient, Arch: runtime.GOARCH}
}

// Path is where Ensure installs name.
func (t *Tools) Path(name string) (string, error) {
	pin, ok := t.Pins[name]
	if !ok {
		return "", fmt.Errorf("tools: %s is not pinned", name)
	}
	return filepath.Join(t.Dir, name+"-"+pin.Version), nil
}

// Ensure returns the path of name's pinned version, downloading it first when
// the installed file is missing or no longer hashes to the pin. There is no
// fallback version: a download that fails or does not match fails the call.
func (t *Tools) Ensure(ctx context.Context, name string) (string, error) {
	pin, ok := t.Pins[name]
	if !ok {
		return "", fmt.Errorf("tools: %s is not pinned", name)
	}
	asset, ok := pin.Assets[t.Arch]
	if !ok {
		return "", errcode.New(errcode.ToolsDownloadFailed, fmt.Sprintf("%s %s has no %s build", name, pin.Version, t.Arch))
	}
	final := filepath.Join(t.Dir, name+"-"+pin.Version)

	for !t.mu.TryLock() {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(toolLockPoll):
		}
	}
	defer t.mu.Unlock()
	if err := os.MkdirAll(t.Dir, 0o755); err != nil { //nolint:gosec // G301: programs root runs, readable like /usr/bin
		return "", fmt.Errorf("tools: %w", err)
	}
	unlock, err := toolLock(ctx, filepath.Join(t.Dir, name+".lock"))
	if err != nil {
		return "", err
	}
	defer unlock()

	if sum, err := toolFileSum(final); err == nil && sum == asset.BinarySHA256 {
		return final, nil
	}
	if err := t.download(ctx, pin, asset, final); err != nil {
		return "", err
	}
	return final, nil
}

func (t *Tools) download(ctx context.Context, pin ToolPin, asset ToolAsset, final string) error {
	ctx, cancel := context.WithTimeout(ctx, ToolDownloadTimeout)
	defer cancel()
	failed := func(err error) error {
		return errcode.Wrap(errcode.ToolsDownloadFailed, err, "download "+asset.Name)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pin.BaseURL+asset.Name, nil)
	if err != nil {
		return failed(err)
	}
	resp, err := t.Client.Do(req)
	if err != nil {
		return failed(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return failed(fmt.Errorf("HTTP %d", resp.StatusCode))
	}

	compressed, err := os.CreateTemp(t.Dir, ".download-*")
	if err != nil {
		return failed(err)
	}
	defer func() { _ = compressed.Close(); _ = os.Remove(compressed.Name()) }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(compressed, h), io.LimitReader(resp.Body, toolMaxAsset+1))
	if err != nil {
		return failed(err)
	}
	if n > toolMaxAsset {
		return failed(fmt.Errorf("the asset is larger than %d bytes", toolMaxAsset))
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != asset.SHA256 {
		return errcode.New(errcode.ToolsChecksumMismatch, fmt.Sprintf("%s has SHA-256 %s, want %s", asset.Name, got, asset.SHA256))
	}
	if _, err := compressed.Seek(0, io.SeekStart); err != nil {
		return failed(err)
	}

	binary, err := os.CreateTemp(t.Dir, ".binary-*")
	if err != nil {
		return failed(err)
	}
	defer func() { _ = binary.Close(); _ = os.Remove(binary.Name()) }()
	h = sha256.New()
	n, err = io.Copy(io.MultiWriter(binary, h), io.LimitReader(bzip2.NewReader(compressed), toolMaxBinary+1))
	if err != nil {
		return failed(fmt.Errorf("decompress: %w", err))
	}
	if n > toolMaxBinary {
		return failed(fmt.Errorf("the program is larger than %d bytes", toolMaxBinary))
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != asset.BinarySHA256 {
		return errcode.New(errcode.ToolsChecksumMismatch, fmt.Sprintf("%s decompresses to SHA-256 %s, want %s", asset.Name, got, asset.BinarySHA256))
	}
	if err := binary.Chmod(0o755); err != nil { //nolint:gosec // G302: an executable root runs
		return failed(err)
	}
	if err := binary.Sync(); err != nil {
		return failed(err)
	}
	if err := os.Rename(binary.Name(), final); err != nil {
		return failed(err)
	}
	return syncDir(t.Dir)
}

// Prune removes every installed version of name but keep. Callers hold the
// host backup lock, so no run is using a version being removed.
func (t *Tools) Prune(name, keep string) error {
	entries, err := os.ReadDir(t.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("tools: %w", err)
	}
	for _, e := range entries {
		version, ok := strings.CutPrefix(e.Name(), name+"-")
		if !ok || version == keep || !e.Type().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(t.Dir, e.Name())); err != nil {
			return fmt.Errorf("tools: %w", err)
		}
	}
	return nil
}

// toolFileSum hashes path, refusing anything but a regular file.
func toolFileSum(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0) //nolint:gosec // G304: a path below the tools directory
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// toolLock takes an exclusive flock on path, polling so ctx can end the wait.
func toolLock(ctx context.Context, path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600) //nolint:gosec // G304: a path below the tools directory
	if err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) //nolint:gosec // G115: a file descriptor fits an int
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			_ = f.Close()
			return nil, fmt.Errorf("tools: lock %s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(toolLockPoll):
		}
	}
}

// syncDir makes a rename in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // G304: the tools directory
	if err != nil {
		return fmt.Errorf("tools: %w", err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("tools: %w", err)
	}
	return nil
}
