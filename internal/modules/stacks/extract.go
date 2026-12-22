package stacks

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
)

const (
	// maxExtractFile and maxExtractTotal bound what one plan-time extract
	// holds in memory and on disk.
	maxExtractFile  = 64 << 20
	maxExtractTotal = 1 << 30
)

// extractDir is what an archive is extracted into: a directory its paths
// cannot leave, as an os.Root or a core.TreeFiles is.
type extractDir interface {
	MkdirAll(rel string, mode fs.FileMode) error
	WriteFile(rel string, data []byte, mode fs.FileMode) error
	RemoveAll(rel string) error
}

// ExtractArchive writes the tar archive r, as git archive makes it, into
// rel below dir: regular files and directories only. A symlink, hard link,
// device, FIFO, absolute or climbing entry fails the extract, and rel is
// removed with whatever was already written.
func ExtractArchive(r io.Reader, dir extractDir, rel string) (err error) {
	if err := dir.MkdirAll(rel, 0o700); err != nil {
		return fmt.Errorf("stacks: create %s: %w", rel, err)
	}
	defer func() {
		if err != nil {
			_ = dir.RemoveAll(rel)
		}
	}()
	tr := tar.NewReader(r)
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("stacks: read the archive: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue // git archive's commit id
		}
		name := strings.TrimSuffix(h.Name, "/")
		if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("stacks: the archive entry %q leaves its directory", h.Name)
		}
		target := rel + "/" + name
		switch h.Typeflag {
		case tar.TypeDir:
			if err := dir.MkdirAll(target, 0o755); err != nil {
				return fmt.Errorf("stacks: create %s: %w", name, err)
			}
		case tar.TypeReg:
			total += h.Size
			if h.Size > maxExtractFile || total > maxExtractTotal {
				return fmt.Errorf("stacks: the archive entry %q is too large", h.Name)
			}
			data, err := io.ReadAll(io.LimitReader(tr, maxExtractFile))
			if err != nil {
				return fmt.Errorf("stacks: read %s: %w", name, err)
			}
			if d := path.Dir(name); d != "." {
				if err := dir.MkdirAll(rel+"/"+d, 0o755); err != nil {
					return fmt.Errorf("stacks: create %s: %w", d, err)
				}
			}
			mode := fs.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755
			}
			if err := dir.WriteFile(target, data, mode); err != nil {
				return fmt.Errorf("stacks: write %s: %w", name, err)
			}
		default:
			return fmt.Errorf("stacks: the archive entry %q is not a regular file or directory", h.Name)
		}
	}
}
