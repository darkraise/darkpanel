// Package enginetest is a host on which engine.CheckComposeRun passes, for
// the tests of the modules that run Compose.
package enginetest

import (
	"io/fs"
	"strings"
	"syscall"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
)

// File is a path of the fake host: its mode and owner.
type File struct {
	Perm fs.FileMode
	UID  uint32
}

// Name is empty: the check reads no name.
func (f File) Name() string { return "" }

// Size is zero.
func (f File) Size() int64 { return 0 }

// Mode is Perm.
func (f File) Mode() fs.FileMode { return f.Perm }

// ModTime is the zero time.
func (f File) ModTime() time.Time { return time.Time{} }

// IsDir reports whether Perm is a directory's.
func (f File) IsDir() bool { return f.Perm.IsDir() }

// Sys carries the owner as the check reads it.
func (f File) Sys() any { return &syscall.Stat_t{Uid: f.UID} }

// Lstat answers the root-owned Compose plugin of Docker's package and the
// directories on its path, and no other path.
func Lstat(path string) (fs.FileInfo, error) {
	switch {
	case path == engine.ComposePlugin:
		return File{Perm: 0o755}, nil
	case path == "/", strings.HasPrefix(engine.ComposePlugin, path+"/"):
		return File{Perm: fs.ModeDir | 0o755}, nil
	}
	return nil, fs.ErrNotExist
}

// ReadFile answers that no file exists.
func ReadFile(string) ([]byte, error) { return nil, fs.ErrNotExist }
