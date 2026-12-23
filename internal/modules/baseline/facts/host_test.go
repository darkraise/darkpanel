package facts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/users"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// node is a file, a folder or a link of a fakeHost.
type node struct {
	inode
	text string // of a file
	to   string // of a link
}

// fakeHost is a host in memory. A path nobody made does not exist.
type fakeHost struct {
	t          *testing.T
	nodes      map[string]node
	mounts     string // of /proc/self/mountinfo
	accounts   []users.AccountFact
	unread     []string // lines of the account files that hold none
	keys       map[string]string
	refused    map[string]error // why an account's keys cannot be read
	groups     map[int]string
	ifaces     []netstat.Interface
	routes     []netstat.Route
	sockets    []netstat.Socket
	procs      map[int]process
	engine     *fakeEngine
	exposure   firewall.ExposureView
	clockSet   bool
	uptime     int64
	found      []string // files that run as root whoever starts them
	owners     map[string]string
	searched   []folder  // where the search looked
	walker     *walker   // what looked there
	until      time.Time // when the search had to end
	unfinished []string
	touched    []string // every path that was looked at, listed or read
	opened     []string // those that were read
}

const rootMount = "30 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n"

func newHost(t *testing.T) *fakeHost {
	t.Helper()
	h := &fakeHost{t: t, nodes: map[string]node{}, mounts: rootMount, keys: map[string]string{}, refused: map[string]error{},
		groups: map[int]string{0: "root"}, procs: map[int]process{}, owners: map[string]string{}, clockSet: true}
	h.dir(dpkgInfo, 0, 0, 0o755)
	return h
}

func (h *fakeHost) put(name string, n node) {
	for dir := path.Dir(name); ; dir = path.Dir(dir) {
		if _, ok := h.nodes[dir]; !ok {
			h.nodes[dir] = node{inode: inode{mode: unix.S_IFDIR | 0o755}}
		}
		if dir == "/" {
			break
		}
	}
	h.nodes[name] = n
}

func (h *fakeHost) dir(name string, uid, gid int, mode uint32) {
	h.put(name, node{inode: inode{mode: unix.S_IFDIR | mode, uid: uid, gid: gid}})
}

func (h *fakeHost) file(name string, uid, gid int, mode uint32, text string) {
	h.put(name, node{inode: inode{mode: unix.S_IFREG | mode, uid: uid, gid: gid}, text: text})
}

// root makes a file that only root can change.
func (h *fakeHost) root(name, text string) { h.file(name, 0, 0, 0o644, text) }

func (h *fakeHost) link(name, to string) {
	h.put(name, node{inode: inode{mode: unix.S_IFLNK | 0o777}, to: to})
}

// at returns the node at name, which must have no link on its way, as the
// functions of deps ask for it.
func (h *fakeHost) at(op, name string) (node, error) {
	h.touched = append(h.touched, name)
	for dir := path.Dir(name); dir != "/"; dir = path.Dir(dir) {
		if h.nodes[dir].to != "" {
			h.t.Errorf("%s %s goes through the link %s", op, name, dir)
		}
	}
	n, ok := h.nodes[name]
	if !ok {
		return node{}, &fs.PathError{Op: op, Path: name, Err: unix.ENOENT}
	}
	return n, nil
}

func (h *fakeHost) deps() *deps {
	return &deps{
		mountinfo: func() ([]byte, error) { return []byte(h.mounts), nil },
		lstat: func(name string) (inode, error) {
			n, err := h.at("lstat", name)
			return n.inode, err
		},
		readlink: func(name string) (string, error) {
			n, err := h.at("readlink", name)
			return n.to, err
		},
		list: func(name string) ([]string, error) {
			if _, err := h.at("open", name); err != nil {
				return nil, err
			}
			var names []string
			for p := range h.nodes {
				if p != "/" && path.Dir(p) == name {
					names = append(names, path.Base(p))
				}
			}
			return slices.Sorted(slices.Values(names)), nil
		},
		read: func(name string, limit int64) ([]byte, error) {
			h.opened = append(h.opened, name)
			n, err := h.at("open", name)
			switch {
			case err != nil:
				return nil, err
			case n.mode&unix.S_IFMT != unix.S_IFREG:
				return nil, fmt.Errorf("platform: %s is not a regular file", name)
			case int64(len(n.text)) > limit:
				return nil, fmt.Errorf("platform: %s is larger than %d bytes", name, limit)
			}
			return []byte(n.text), nil
		},
		hostname: func() (string, error) { return "web-1", nil },
		accounts: func(time.Time) ([]users.AccountFact, []string, error) { return slices.Clone(h.accounts), h.unread, nil },
		group:    func(gid int) string { return h.groups[gid] },
		keys: func(_ context.Context, account string) ([]byte, error) {
			return []byte(h.keys[account]), h.refused[account]
		},
		interfaces: func() ([]netstat.Interface, error) { return h.ifaces, nil },
		routes: func(f netstat.Family) ([]netstat.Route, error) {
			return slices.DeleteFunc(slices.Clone(h.routes), func(r netstat.Route) bool { return r.Dst.Addr().Is4() != (f == netstat.IPv4) }), nil
		},
		sockets: func() ([]netstat.Socket, error) { return h.sockets, nil },
		process: func(pid int) process { return h.procs[pid] },
		exposure: func(context.Context, core.Env) (firewall.ExposureView, error) {
			return h.exposure, nil
		},
		docker:   func() engine { return h.engine },
		clockSet: func() (bool, error) { return h.clockSet, nil },
		uptime:   func() (int64, error) { return h.uptime, nil },
		search: func(ctx context.Context, w *walker, folders []folder) searched {
			h.searched, h.walker = folders, w
			h.until, _ = ctx.Deadline()
			return searched{files: h.found, unfinished: h.unfinished}
		},
		packages: func(paths []string) (map[string]string, error) {
			out := map[string]string{}
			for _, p := range paths {
				out[p] = h.owners[p]
			}
			return out, nil
		},
	}
}

// read is what a part of the host gives.
func (h *fakeHost) read(part string, env core.Env, in Input) (Facts, reading) {
	h.t.Helper()
	got, err := newReader(h.deps()).parts[part](context.Background(), env, in)
	if err != nil {
		h.t.Fatalf("%s: %v", part, err)
	}
	return answerOf(map[string]reading{part: got}), got
}

func route(dst, kind, iface string) netstat.Route {
	return netstat.Route{Dst: netip.MustParsePrefix(dst), Type: kind, OutIface: iface}
}

// listen adds a socket that waits, held by the processes pids.
func (h *fakeHost) listen(proto netstat.Proto, addr string, uid uint32, pids ...int) {
	at := netip.MustParseAddrPort(addr)
	s := netstat.Socket{Proto: proto, Family: netstat.IPv4, Local: at, State: netstat.StateListen, UID: uid}
	if proto == netstat.ProtoUDP {
		s.State = netstat.StateClose
	}
	if !at.Addr().Is4() {
		s.Family = netstat.IPv6
	}
	for _, pid := range pids {
		s.Processes = append(s.Processes, netstat.Process{PID: pid, Comm: h.procs[pid].comm})
	}
	h.sockets = append(h.sockets, s)
}

// connect adds a connection to the port of local, held by the process pid.
func (h *fakeHost) connect(local string, pid int) {
	h.sockets = append(h.sockets, netstat.Socket{Proto: netstat.ProtoTCP, Family: netstat.IPv4, Local: netip.MustParseAddrPort(local), State: netstat.StateEstablished,
		Processes: []netstat.Process{{PID: pid, Comm: h.procs[pid].comm}}})
}

// programs answers the programs that a part runs, by their command line. One
// that is not among them does not exist.
type programs map[string]core.CmdResult

func (p programs) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	line := strings.Join(append([]string{cmd.Path}, cmd.Args...), " ")
	res, ok := p[line]
	if !ok {
		return core.CmdResult{}, fmt.Errorf("platform: run %s: %w", cmd.Path, os.ErrNotExist)
	}
	return res, ctx.Err()
}

func (programs) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("not used")
}

func (programs) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("not used")
}

// units answers the states of units; one that is not among them does not
// exist.
type units struct {
	core.Units
	active map[string]string // their ActiveState
	sub    map[string]string // their SubState
}

func (u units) State(_ context.Context, unit string) (core.UnitState, error) {
	if u.active[unit] == "" && u.sub[unit] == "" {
		return core.UnitState{LoadState: "not-found", ActiveState: "inactive", SubState: "dead"}, nil
	}
	return core.UnitState{LoadState: "loaded", ActiveState: u.active[unit], SubState: u.sub[unit]}, nil
}

// fakeEngine is a Docker Engine with containers by their id.
type fakeEngine struct {
	info       dockerapi.SystemInfo
	containers map[string]dockerapi.ContainerJSON
	err        error
}

func (e *fakeEngine) Info(context.Context) (dockerapi.SystemInfo, error) { return e.info, e.err }

func (e *fakeEngine) ListContainers(context.Context, dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error) {
	var out []dockerapi.ContainerSummary
	for _, id := range slices.Sorted(maps.Keys(e.containers)) {
		out = append(out, dockerapi.ContainerSummary{ID: id, Names: []string{e.containers[id].Name}})
	}
	return out, e.err
}

func (e *fakeEngine) InspectContainer(_ context.Context, id string) (dockerapi.ContainerJSON, error) {
	c, ok := e.containers[id]
	if !ok || c.State.Dead {
		return dockerapi.ContainerJSON{}, &dockerapi.APIError{StatusCode: 404, Message: "No such container: " + id}
	}
	return c, nil
}

func (e *fakeEngine) Close() {}
