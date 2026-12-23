package facts

import (
	"context"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/users"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// deps is the host as the readers see it; tests replace it, so that none
// touches the machine it runs on.
type deps struct {
	// The files of the host. No path given to them has a link on its way to
	// the last name.
	mountinfo func() ([]byte, error)
	lstat     func(name string) (inode, error)
	readlink  func(name string) (string, error)
	list      func(dir string) ([]string, error)
	read      func(name string, limit int64) ([]byte, error)

	hostname   func() (string, error)
	accounts   func(now time.Time) ([]users.AccountFact, []string, error)
	group      func(gid int) string // "" when no group has the id
	keys       func(ctx context.Context, account string) ([]byte, error)
	interfaces func() ([]netstat.Interface, error)
	routes     func(netstat.Family) ([]netstat.Route, error)
	sockets    func() ([]netstat.Socket, error)
	process    func(pid int) process
	exposure   func(ctx context.Context, env core.Env) (firewall.ExposureView, error)
	docker     func() engine
	clockSet   func() (bool, error)
	uptime     func() (int64, error) // in seconds
	search     func(ctx context.Context, w *walker, folders []folder) searched
	packages   func(files []string) (map[string]string, error)
}

// process is what the facts use of a process. It is empty for one that has
// ended.
type process struct {
	comm    string
	program string // the path of the program that it runs
	own     bool   // it runs the agent's own program file
}

func hostDeps() *deps {
	return &deps{
		mountinfo:  func() ([]byte, error) { return os.ReadFile("/proc/self/mountinfo") },
		lstat:      lstat,
		readlink:   os.Readlink,
		list:       list,
		read:       platform.ReadRegularFile,
		hostname:   os.Hostname,
		accounts:   users.AccountFacts,
		group:      groupName,
		keys:       platform.NewHomeFiles("/etc/passwd").ReadAuthorizedKeys,
		interfaces: netstat.Interfaces,
		routes:     netstat.Routes,
		sockets:    netstat.Sockets,
		process:    func(pid int) process { return processAt("/proc", pid) },
		exposure:   firewall.BareExposure,
		docker:     func() engine { return dockerapi.New(dockerapi.DefaultSocket) },
		clockSet:   clockSet,
		uptime:     uptime,
		search:     func(ctx context.Context, w *walker, folders []folder) searched { return w.search(ctx, folders) },
		packages:   func(files []string) (map[string]string, error) { return packagesOf(dpkgInfo, files) },
	}
}

func newReader(d *deps) *reader {
	return &reader{
		turn: make(chan struct{}, 1), stuck: map[string]bool{},
		parts: map[string]partFunc{
			PartOS: d.readOS, PartSSH: d.readSSH, PartAccounts: d.readAccounts, PartKeys: d.readKeys, PartSudo: d.readSudo,
			PartApt: d.readApt, PartPackages: d.readPackages, PartListeners: d.readListeners, PartExposure: d.readExposure,
			PartDocker: d.readDocker, PartFiles: d.readFiles, PartSecrets: d.readSecrets, PartKernel: d.readKernel,
			PartSysctls: d.readSysctls, PartSetuid: d.readSetuid,
		},
	}
}

func lstat(name string) (inode, error) {
	var st unix.Stat_t
	if err := unix.Lstat(name, &st); err != nil {
		return inode{}, &fs.PathError{Op: "lstat", Path: name, Err: err}
	}
	return inode{mode: st.Mode, uid: int(st.Uid), gid: int(st.Gid)}, nil
}

func list(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names, err
}

func groupName(gid int) string {
	g, err := user.LookupGroupId(strconv.Itoa(gid))
	if err != nil {
		return ""
	}
	return g.Name
}

// processAt reads the process pid below the proc root.
func processAt(root string, pid int) process {
	dir := filepath.Join(root, strconv.Itoa(pid))
	comm, _ := os.ReadFile(filepath.Join(dir, "comm")) //nolint:gosec // G304: the proc root joined with a number
	p := process{comm: strings.TrimSuffix(string(comm), "\n")}
	program, err := os.Readlink(filepath.Join(dir, "exe"))
	if err != nil {
		return p
	}
	// The kernel marks a program whose file was replaced, as an upgrade does.
	p.program = strings.TrimSuffix(program, " (deleted)")
	if self, err := os.Readlink(filepath.Join(root, "self", "exe")); err == nil && self == program {
		// In a container another file can have the same path.
		a, aerr := os.Stat(filepath.Join(root, "self", "exe"))
		b, berr := os.Stat(filepath.Join(dir, "exe"))
		p.own = aerr == nil && berr == nil && os.SameFile(a, b)
	}
	return p
}
