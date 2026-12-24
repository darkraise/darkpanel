package headscale

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine/enginetest"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi/fake"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

var (
	rigT0    = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	rigAdmin = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin, Source: "test"}
	errNone  = &dockerapi.APIError{StatusCode: http.StatusNotFound, Message: "no such object"}
)

const rigDomain = "hs.example.com"

// With these a step has a request of the server end without an answer, and with the second the server did what it asks.
var errSilent, errLost = errors.New("silent"), errors.New("lost")

// rigRelays is a relay list as Tailscale publishes it.
const rigRelays = `{"Regions": {"1": {"RegionID": 1, "RegionCode": "nyc", "RegionName": "New York City", "Latitude": 40.7128, "Longitude": -74.006,
	"Nodes": [{"Name": "1f", "RegionID": 1, "HostName": "derp1f.tailscale.com", "IPv4": "199.38.181.104", "IPv6": "2607:f740:f::bc", "CanPort80": true}]}}}`

// fakeVolume is a directory, and the server whose data is in it.
type fakeVolume struct {
	dockerapi.Volume
	owner  map[string]int
	server *fake.Server
}

// fakeDocker is the Docker Engine of a host: its objects are in memory, a volume is a directory, and a running server
// is a fake one that srv lets through.
type fakeDocker struct {
	t   *testing.T
	dir string
	srv *httptest.Server
	// step is told each call that changes something and each request of the server before it is done, and fails it.
	step func(name string) error
	// hang holds a lost answer back, once the server did what was asked.
	hang func()
	registryauthtest.Registries
	// onPull says whether the registry gives an image to a pull with a sign-in; nil gives it to anybody.
	onPull func(dockerapi.RegistryAuth) error

	mu         sync.Mutex
	made       int
	images     map[string]bool
	networks   map[string]*dockerapi.Network
	volumes    map[string]*fakeVolume
	containers map[string]*dockerapi.ContainerJSON
	log        string
	exec       func(key string) (code int, stdout, stderr string) // nil for the key as the command prints it
	keys       []string                                           // every API key that the command made
	requests   int
	saved      map[string]*fake.Server // the data that was copied out of a volume, by what stands for it in the copy
	lacks      string                  // the file that such a copy lacks
	link       string                  // a symbolic link that somebody put into the data, "" for none
}

func newFakeDocker(t *testing.T) *fakeDocker {
	d := &fakeDocker{t: t, dir: t.TempDir(), images: map[string]bool{}, networks: map[string]*dockerapi.Network{}, volumes: map[string]*fakeVolume{},
		containers: map[string]*dockerapi.ContainerJSON{}, saved: map[string]*fake.Server{}}
	d.srv = httptest.NewServer(d)
	t.Cleanup(d.srv.Close)
	return d
}

func (d *fakeDocker) do(step string) error {
	d.mu.Lock()
	f := d.step
	d.mu.Unlock()
	if f == nil {
		return nil
	}
	return f(step)
}

func (d *fakeDocker) id(kind string) string {
	d.made++
	return fmt.Sprintf("%s-%d", kind, d.made)
}

// ServeHTTP is what listens at the server's address: nothing while the container is down.
func (d *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.requests++
	c, v := d.containers[containerName], d.volumes[volumeName]
	d.mu.Unlock()
	if c == nil || !c.State.Running || v == nil {
		panic(http.ErrAbortHandler)
	}
	switch err := d.do(r.Method + " " + r.URL.Path); {
	case errors.Is(err, errSilent):
		panic(http.ErrAbortHandler)
	case errors.Is(err, errLost):
		v.server.ServeHTTP(httptest.NewRecorder(), r)
		if d.hang != nil {
			d.hang()
		}
		panic(http.ErrAbortHandler)
	case err != nil:
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"code":2,"message":"`+err.Error()+`","details":[]}`) //nolint:gosec // G705: no browser reads it
		return
	}
	v.server.ServeHTTP(w, r)
}

func (d *fakeDocker) Version(context.Context) (dockerapi.VersionInfo, error) {
	return dockerapi.VersionInfo{APIVersion: dockerapi.MaxAPIVersion}, nil
}

func (d *fakeDocker) ListNetworks(context.Context, dockerapi.Filters) ([]dockerapi.Network, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []dockerapi.Network
	for _, n := range d.networks {
		out = append(out, *n)
	}
	return out, nil
}

func (d *fakeDocker) InspectNetwork(_ context.Context, id string) (dockerapi.Network, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.networks[id]
	if n == nil {
		return dockerapi.Network{}, errNone
	}
	return *n, nil
}

func (d *fakeDocker) CreateNetwork(_ context.Context, n dockerapi.NetworkCreate) (string, error) {
	if err := d.do("create network"); err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	made := &dockerapi.Network{Name: n.Name, ID: d.id("network"), Driver: n.Driver, Labels: n.Labels, IPAM: *n.IPAM}
	d.networks[n.Name] = made
	return made.ID, nil
}

func (d *fakeDocker) RemoveNetwork(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.networks[id] == nil {
		return errNone
	}
	for _, c := range d.containers {
		if c.State.Running && c.NetworkSettings.Networks[id] != nil {
			return &dockerapi.APIError{StatusCode: http.StatusForbidden, Message: "network " + id + " has active endpoints"}
		}
	}
	delete(d.networks, id)
	return nil
}

func (d *fakeDocker) InspectVolume(_ context.Context, name string) (dockerapi.Volume, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v := d.volumes[name]
	if v == nil {
		return dockerapi.Volume{}, errNone
	}
	return v.Volume, nil
}

func (d *fakeDocker) CreateVolume(_ context.Context, v dockerapi.VolumeCreate) (dockerapi.Volume, error) {
	if err := d.do("create volume"); err != nil {
		return dockerapi.Volume{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.volumes[v.Name] == nil {
		id := d.id("volume")
		at := rigT0.Add(time.Duration(d.made) * time.Second).Format(time.RFC3339)
		made := &fakeVolume{Volume: dockerapi.Volume{Name: v.Name, Labels: v.Labels, CreatedAt: at, Mountpoint: filepath.Join(d.dir, id)}, owner: map[string]int{},
			server: fake.New()}
		if err := os.MkdirAll(made.Mountpoint, 0o700); err != nil {
			return dockerapi.Volume{}, err
		}
		d.volumes[v.Name] = made
	}
	return d.volumes[v.Name].Volume, nil
}

func (d *fakeDocker) RemoveVolume(_ context.Context, name string, _ bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.volumes[name] == nil {
		return errNone
	}
	for _, c := range d.containers {
		if mounts(c, name) {
			return &dockerapi.APIError{StatusCode: http.StatusConflict, Message: "volume is in use"}
		}
	}
	delete(d.volumes, name)
	return nil
}

func (d *fakeDocker) ListContainers(_ context.Context, o dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []dockerapi.ContainerSummary
	for name, c := range d.containers {
		networked := len(o.Filters["network"]) == 0 || c.NetworkSettings.Networks[o.Filters["network"][0]] != nil
		if networked && (len(o.Filters["volume"]) == 0 || mounts(c, o.Filters["volume"][0])) && (o.All || c.State.Running) {
			out = append(out, dockerapi.ContainerSummary{ID: c.ID, Names: []string{"/" + name}})
		}
	}
	return out, nil
}

func mounts(c *dockerapi.ContainerJSON, volume string) bool {
	return slices.ContainsFunc(c.HostConfig.Mounts, func(m dockerapi.Mount) bool { return m.Source == volume })
}

// proxy puts a stopped container of the admin's on the server's network.
func (d *fakeDocker) proxy(name string) {
	c := &dockerapi.ContainerJSON{ID: d.id("container"), Name: "/" + name}
	c.NetworkSettings.Networks = map[string]*dockerapi.EndpointSettings{networkName: {}}
	d.containers[name] = c
}

func (d *fakeDocker) InspectContainer(_ context.Context, name string) (dockerapi.ContainerJSON, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.containers[name]
	if c == nil {
		return dockerapi.ContainerJSON{}, errNone
	}
	out := *c
	e := *c.NetworkSettings.Networks[networkName]
	out.NetworkSettings.Networks = map[string]*dockerapi.EndpointSettings{networkName: &e}
	return out, nil
}

func (d *fakeDocker) CreateContainer(_ context.Context, cfg dockerapi.ContainerCreate) (string, error) {
	if err := d.do("create container"); err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case !d.images[cfg.Image], d.networks[cfg.HostConfig.NetworkMode] == nil:
		return "", errNone
	case d.containers[cfg.Name] != nil:
		return "", &dockerapi.APIError{StatusCode: http.StatusConflict, Message: "the name is in use"}
	}
	c := &dockerapi.ContainerJSON{ID: d.id("container"), Name: "/" + cfg.Name, Config: cfg.ContainerConfig, HostConfig: *cfg.HostConfig,
		State: dockerapi.ContainerState{Status: "created"}}
	c.NetworkSettings.Networks = cfg.NetworkingConfig.EndpointsConfig
	d.containers[cfg.Name] = c
	return c.ID, nil
}

// StartContainer starts a server whose volume has all that it reads, and any other ends at once.
func (d *fakeDocker) StartContainer(_ context.Context, name string) (bool, error) {
	if err := d.do("start container"); err != nil {
		return false, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.containers[name]
	if c == nil {
		return false, errNone
	}
	v := d.volumes[volumeName]
	for _, f := range []string{configFile, relaysFile, ownRelaysFile} {
		if _, err := os.Stat(filepath.Join(v.Mountpoint, f)); err != nil {
			d.log = "Error: " + err.Error()
			c.State = dockerapi.ContainerState{Status: "restarting", Running: true, Restarting: true}
			c.RestartCount = 5
			return true, nil
		}
	}
	if v.owner[dataDir] != serverUser {
		return false, errors.New("fakeDocker: the server cannot write its data")
	}
	c.State = dockerapi.ContainerState{Status: "running", Running: true}
	v.server.SetRelease(releaseOf(c.Config.Image))
	v.server.Restart()
	e := c.NetworkSettings.Networks[networkName]
	e.IPAddress = e.IPAMConfig.IPv4Address
	return true, nil
}

func (d *fakeDocker) StopContainer(_ context.Context, name string, _ time.Duration) (bool, error) {
	if err := d.do("stop container"); err != nil {
		return false, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.containers[name]
	if c == nil {
		return false, errNone
	}
	c.State = dockerapi.ContainerState{Status: "exited"}
	c.NetworkSettings.Networks[networkName].IPAddress = netip.Addr{}
	return true, nil
}

func (d *fakeDocker) RestartContainer(ctx context.Context, name string, grace time.Duration) error {
	if _, err := d.StopContainer(ctx, name, grace); err != nil {
		return err
	}
	_, err := d.StartContainer(ctx, name)
	return err
}

func (d *fakeDocker) RemoveContainer(_ context.Context, name string, _ dockerapi.RemoveContainerOptions) error {
	if err := d.do("remove container"); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.containers[name] == nil {
		return errNone
	}
	delete(d.containers, name)
	return nil
}

// CopyFromContainer archives the data directory of a server that is stopped, as it is then.
func (d *fakeDocker) CopyFromContainer(_ context.Context, name, path string) (io.ReadCloser, error) {
	if err := d.do("copy data"); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.containers[name]; c == nil || path != volumePath+"/data" {
		return nil, errNone
	} else if c.State.Running {
		return nil, errors.New("fakeDocker: the server writes to its data while that is copied")
	}
	id := d.id("data")
	d.saved[id] = d.volumes[volumeName].server.Copy()
	content := []file{{name: dataDir, mode: 0o700, owner: serverUser}, {name: dataDir + "db.sqlite", text: id, mode: 0o600, owner: serverUser},
		{name: dataDir + "noise_private.key", text: "privkey", mode: 0o600, owner: serverUser}}
	packed, err := archive(slices.DeleteFunc(content, func(f file) bool { return f.name == d.lacks }), rigT0)
	if err == nil && d.link != "" {
		packed.Truncate(packed.Len() - 1024) // the end of the archive
		w := tar.NewWriter(packed)
		err = errors.Join(w.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: d.link, Linkname: "../../../../../../etc/shadow"}), w.Close())
	}
	return io.NopCloser(packed), err
}

func (d *fakeDocker) CopyToContainer(_ context.Context, name, path string, archive io.Reader) error {
	if err := d.do("write files"); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.containers[name] == nil || path != volumePath {
		return errNone
	}
	v := d.volumes[volumeName]
	for r := tar.NewReader(archive); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		at := filepath.Join(v.Mountpoint, filepath.FromSlash(h.Name)) //nolint:gosec // G305: the module's own archive
		v.owner[h.Name] = h.Uid
		if strings.HasSuffix(h.Name, "/") {
			if err := os.MkdirAll(at, 0o700); err != nil {
				return err
			}
			continue
		}
		text, err := io.ReadAll(r)
		if err == nil {
			_ = os.Remove(at)
			err = errors.Join(os.WriteFile(at, text, 0o600), os.Chtimes(at, h.ModTime, h.ModTime))
			if s := d.saved[string(text)]; s != nil {
				v.server = s.Copy()
			}
		}
		if err != nil {
			return err
		}
	}
}

func (d *fakeDocker) ExecAttach(_ context.Context, name string, ec dockerapi.ExecCreate, _ io.Reader, stdout io.Writer) (int, []byte, error) {
	if err := d.do("make key"); err != nil {
		return 0, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.containers[name]; c == nil || !c.State.Running || strings.Join(ec.Cmd, " ") != "headscale apikeys create --expiration 90d --output json" {
		return 0, nil, errNone
	}
	key := d.volumes[volumeName].server.NewAPIKey(keyLife)
	d.keys = append(d.keys, key)
	code, out, text := 0, fmt.Sprintf("%q\n", key), ""
	if d.exec != nil {
		code, out, text = d.exec(key)
	}
	_, err := io.WriteString(stdout, out)
	return code, []byte(text), err
}

func (d *fakeDocker) InspectImage(_ context.Context, ref string) (dockerapi.ImageInspect, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.images[ref] {
		return dockerapi.ImageInspect{}, errNone
	}
	return dockerapi.ImageInspect{}, nil
}

func (d *fakeDocker) Pull(_ context.Context, ref string, auth dockerapi.RegistryAuth) error {
	if err := d.do("pull image"); err != nil {
		return err
	}
	if d.onPull != nil {
		if err := d.onPull(auth); err != nil {
			return err
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.images[ref] = true
	return nil
}

func (d *fakeDocker) LogTail(context.Context, string) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return []byte(d.log), nil
}

// change runs f on the objects of the host, as somebody beside Darkpanel would change them.
func (d *fakeDocker) change(f func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f()
}

// left names what is there with the module's names.
func (d *fakeDocker) left() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []string{}
	if d.containers[containerName] != nil {
		out = append(out, "container")
	}
	if d.networks[networkName] != nil {
		out = append(out, "network")
	}
	if d.volumes[volumeName] != nil {
		out = append(out, "volume")
	}
	return out
}

// image is the one that the server's container was made of, "" without a container.
func (d *fakeDocker) image() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.containers[containerName]; c != nil {
		return c.Config.Image
	}
	return ""
}

func (d *fakeDocker) server() *fake.Server {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.volumes[volumeName].server
}

// files is the agent's own writer, which deletes the copies of the server's data after a step.
type files struct {
	core.FileWriter
	d *fakeDocker
}

// WriteManaged gives what the agent keeps for root to whoever runs the tests.
func (f files) WriteManaged(ctx context.Context, module, dir, name string, data []byte, mode fs.FileMode, uid, gid int) error {
	if uid != 0 || gid != 0 {
		return fmt.Errorf("the file goes to %d:%d, want root", uid, gid)
	}
	return f.FileWriter.WriteManaged(ctx, module, dir, name, data, mode, os.Getuid(), os.Getgid())
}

func (f files) RemoveManaged(ctx context.Context, module, dir, name string) error {
	if err := f.d.do("remove copy"); err != nil {
		return err
	}
	return f.FileWriter.RemoveManaged(ctx, module, dir, name)
}

// owned takes each directory for one of the module's.
type owned struct{ core.Ownership }

func (owned) Record(context.Context, core.OwnedEntry) error      { return nil }
func (owned) Owns(context.Context, string, string) (bool, error) { return true, nil }

// taskUnits runs a task unit as the agent's task process does: the unit is active until its attempt ends or somebody
// kills it, after which nobody waits for what it still does.
type taskUnits struct {
	core.Units
	mu     sync.Mutex
	active map[string]bool
	run    func(change, op string, attempt int)
}

func (u *taskUnits) set(name string, on bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active[name] = on
}

func (u *taskUnits) kill() {
	u.mu.Lock()
	defer u.mu.Unlock()
	clear(u.active)
}

func (u *taskUnits) StartTransientService(_ context.Context, name string, svc core.TransientService) error {
	u.set(name, true)
	u.mu.Lock()
	run := u.run
	u.mu.Unlock()
	go func() {
		defer u.set(name, false)
		attempt, _ := strconv.Atoi(svc.ExecStart[5])
		run(svc.ExecStart[3], svc.ExecStart[4], attempt)
	}()
	return nil
}

func (u *taskUnits) State(_ context.Context, name string) (core.UnitState, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if name == firewall.DockerSocket && u.active[name] {
		return core.UnitState{LoadState: "loaded", ActiveState: "active", SubState: "listening"}, nil
	}
	if u.active[name] {
		return core.UnitState{LoadState: "loaded", ActiveState: "active"}, nil
	}
	return core.UnitState{LoadState: "not-found", ActiveState: "inactive"}, nil
}

// rig is an agent's database and engine with the module, on a host that hs.example.com leads to.
type rig struct {
	t       *testing.T
	db      *store.DB
	dbFile  string
	docker  *fakeDocker
	signIns *registryauthtest.Dir
	m       module
	journal *coretest.MemJournal
	clock   *coretest.FakeClock
	log     *syncBuffer
	units   *taskUnits
	engine  *lifecycle.Engine
	// relays is what the read of Tailscale's list answers, and leads what a look at a name does.
	relays func() ([]byte, error)
	leads  func() ([]netip.Addr, bool, error)
	// viaTailnet is set when the agent reaches its controller through a tailnet.
	viaTailnet bool
	// held is set while a backup works on the server's volume.
	held atomic.Bool
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, dbFile: filepath.Join(t.TempDir(), "agent.db"), docker: newFakeDocker(t), signIns: &registryauthtest.Dir{}, journal: &coretest.MemJournal{}, clock: coretest.NewFakeClock(rigT0),
		log: &syncBuffer{}, units: &taskUnits{active: map[string]bool{}}, relays: func() ([]byte, error) { return []byte(rigRelays), nil }}
	host := netip.MustParsePrefix("203.0.113.7/24")
	r.leads = func() ([]netip.Addr, bool, error) { return []netip.Addr{host.Addr()}, false, nil }
	r.m = module{d: deps{
		docker: r.docker, lstat: r.signIns.Lstat(enginetest.Lstat), readFile: r.signIns.ReadFile(enginetest.ReadFile), copies: filepath.Join(t.TempDir(), "copies"), base: func(netip.Addr) string { return r.docker.srv.URL }, dial: (&net.Dialer{}).DialContext,
		relayList: func(context.Context) ([]byte, error) {
			if err := r.docker.do("read relays"); err != nil {
				return nil, err
			}
			return r.relays()
		},
		look:   func(context.Context, string) ([]netip.Addr, bool, error) { return r.leads() },
		routes: func(netstat.Family) ([]netstat.Route, error) { return nil, nil },
		interfaces: func() ([]netstat.Interface, error) {
			return []netstat.Interface{{Name: "eth0", Up: true, Addrs: []netip.Prefix{host}}}, nil
		},
		sources:        func() []netip.Addr { return []netip.Addr{host.Addr()} },
		linkViaTailnet: func() (bool, error) { return r.viaTailnet, nil },
		held: func(_ context.Context, _ string, volumes ...string) error {
			if r.held.Load() && slices.Contains(volumes, volumeName) {
				return errcode.Wrap(errcode.BackupsBusy, backups.ErrRestoring, "the restore of change r1 keeps the containers of volume "+volumeName+" stopped until it ends")
			}
			return nil
		},
		healthWait: 100 * time.Millisecond, healthPoll: time.Millisecond, answerWait: 5 * time.Second, lastLook: 10 * time.Millisecond,
	}}
	ctx := context.Background()
	var err error
	if r.db, err = store.Open(ctx, r.dbFile); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.db.Close() })
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx, r.db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: "test", BackupRoot: filepath.Join(t.TempDir(), "b"), Keep: 5, Now: rigT0},
		set, []store.MigrationSet{{Module: ID, FS: agentMigrations()}, {Module: backups.ID, FS: backups.Module().Manifest().Migrations[core.SideAgent]},
			{Module: npm.ID, FS: npm.Module().Manifest().Migrations[core.SideAgent]},
			{Module: docker.ID, FS: docker.Module().Manifest().Migrations[core.SideAgent]}}); err != nil {
		t.Fatal(err)
	}
	r.open()
	return r
}

// open starts an engine on the rig's database, as an agent does. One before it is left as it is, as by a process that
// was killed.
func (r *rig) open() {
	r.t.Helper()
	reg, err := core.NewRegistry(r.m)
	if err != nil {
		r.t.Fatal(err)
	}
	writer := platform.NewFiles(platform.FilesConfig{Owned: map[string][]core.OwnedPath{ID: {{Path: r.m.d.copies, Kind: core.OwnedManagedDir, Pattern: copyPattern}}},
		Ownership: owned{}, Clock: r.clock, TestMode: true})
	cfg := lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: r.journal, Redact: schema.Redact,
		Base: core.Env{HostID: "h1", DB: r.db, Sealer: coretest.Sealer{}, Clock: r.clock, Log: slog.New(slog.NewTextHandler(r.log, nil)), Files: r.signIns.Files(files{writer, r.docker})},
	}
	process, err := lifecycle.New(cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(process.Close)
	r.units.mu.Lock()
	r.units.run = func(change, op string, attempt int) {
		if err := process.RunTask(context.Background(), change, op, attempt); err != nil {
			_, _ = r.log.Write([]byte("the task process: " + err.Error()))
		}
	}
	r.units.mu.Unlock()
	cfg.ModuleUnits = func(string) core.Units { return r.units }
	cfg.Units, cfg.TaskBinary = r.units, "/usr/local/bin/darkpanel"
	if r.engine, err = lifecycle.New(cfg); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(r.engine.Close)
	if err := r.engine.Recover(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func action(name string) core.ActionRef { return core.ActionRef{Name: "headscale." + name, Version: 1} }

func (r *rig) plan(name string, in any) (core.PlanView, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.engine.Plan(context.Background(), rigAdmin, action(name), raw, core.PlanOptions{})
}

// start plans and applies, and returns the change while it runs.
func (r *rig) start(name string, in any) core.ChangeView {
	r.t.Helper()
	p, err := r.plan(name, in)
	if err != nil {
		r.t.Fatalf("plan %s: %v", name, err)
	}
	c, err := r.engine.Apply(context.Background(), rigAdmin, p.PlanID, core.ApplyOptions{Confirmation: p.Confirmation})
	if err != nil {
		r.t.Fatalf("apply %s: %v", name, err)
	}
	return c
}

// ended waits until a change is no longer under way.
func (r *rig) ended(id string) core.ChangeView {
	r.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		c, err := r.engine.Change(context.Background(), id)
		if err != nil {
			r.t.Fatal(err)
		}
		if !slices.Contains([]string{core.StateApplying, core.StateRecovering, core.StateUndoing}, c.State) {
			return c
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("change %s is still %s", id, c.State)
		}
		if r.clock.Pending() > 0 {
			r.clock.Advance(lifecycle.TaskPoll)
		}
	}
}

func (r *rig) apply(name string, in any) core.ChangeView {
	r.t.Helper()
	return r.ended(r.start(name, in).ID)
}

// deploy has the host run a server.
func (r *rig) deploy(in wire.RunInput) core.ChangeView {
	r.t.Helper()
	c := r.apply("server.run", in)
	if c.State != core.StateCompleted {
		r.t.Fatalf("the deployment ended %s: %+v", c.State, c.Error)
	}
	return c
}

func (r *rig) undo(id string) (core.ChangeView, error) {
	r.t.Helper()
	if _, err := r.engine.Undo(context.Background(), rigAdmin, id, nil); err != nil {
		return core.ChangeView{}, err
	}
	return r.ended(id), nil
}

func (r *rig) status() wire.Status {
	r.t.Helper()
	raw, err := r.engine.Read(context.Background(), rigAdmin, action("server.status"), json.RawMessage(`{}`))
	if err != nil {
		r.t.Fatalf("status: %v", err)
	}
	var out wire.Status
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *rig) exec(query string, args ...any) {
	r.t.Helper()
	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) count(query string) (n int) {
	r.t.Helper()
	if err := r.db.Read().QueryRow(query).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// setStep gives the host's calls a hook.
func (r *rig) setStep(f func(string) error) { r.docker.change(func() { r.docker.step = f }) }

// text is the lines of a plan.
func text(p core.PlanView) string {
	var b strings.Builder
	for _, l := range p.Diff {
		b.WriteString(l.Op + " " + l.Text + "\n")
	}
	return b.String()
}

// done applies a change that has to go through.
func (r *rig) done(name string, in any) core.ChangeView {
	r.t.Helper()
	c := r.apply(name, in)
	if c.State != core.StateCompleted {
		r.t.Fatalf("%s ended %s: %+v", name, c.State, c.Error)
	}
	return c
}

// undone undoes a change that can be undone.
func (r *rig) undone(c core.ChangeView) {
	r.t.Helper()
	if u, err := r.undo(c.ID); err != nil || u.State != core.StateReverted {
		r.t.Fatalf("the undo of %s ended %s, %v: %+v", c.Action, u.State, err, u.Error)
	}
}

func decoded[T any](r *rig, raw json.RawMessage) (out T) {
	r.t.Helper()
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatalf("%s: %v", raw, err)
	}
	return out
}

func read[T any](r *rig, name string) T {
	r.t.Helper()
	raw, err := r.engine.Read(context.Background(), rigAdmin, action(name), json.RawMessage(`{}`))
	if err != nil {
		r.t.Fatalf("%s: %v", name, err)
	}
	return decoded[T](r, raw)
}

// device is the device of that name as the list has it.
func (r *rig) device(name string) wire.Node {
	r.t.Helper()
	for _, n := range read[wire.Nodes](r, "node.list").Nodes {
		if n.Name == name {
			return n
		}
	}
	r.t.Fatalf("there is no device %s", name)
	return wire.Node{}
}

// peopled is a server with a host web-1 that offers two networks, a host web-2, and a laptop of the user laptop.
func peopled(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	r.people()
	return r
}

func (r *rig) people() {
	s := r.docker.server()
	s.Join("web-1", true, "tag:server")
	s.Offer("web-1", "10.0.0.0/24", "10.1.0.0/24", "0.0.0.0/0", "::/0")
	s.Join("web-2", true, "tag:server")
	s.Join("laptop", true)
}

// inside is a change of what a server holds.
type inside struct {
	action string
	in     any
}

// changesOf are changes of every kind in what a peopled server holds. They go through one after the other.
func changesOf(r *rig) []inside {
	r.t.Helper()
	policy := read[wire.Policy](r, "policy.get")
	user := decoded[wire.User](r, r.done("user.create", wire.UserCreateInput{Name: "bob"}).Output)
	r.done("key.create", wire.KeyCreateInput{Tags: []string{"tag:server"}, ExpiresInSeconds: 3600})
	key := read[wire.JoinKeys](r, "key.list").Keys[0]
	web, laptop := r.device("web-1").ID, r.device("laptop").ID
	return []inside{
		{"user.create", wire.UserCreateInput{Name: "alice"}},
		{"user.delete", wire.UserInput{User: user.ID}},
		{"key.create", wire.KeyCreateInput{User: "alice", ExpiresInSeconds: 3600}},
		{"key.revoke", wire.KeyRevokeInput{Key: key.ID}},
		{"node.register", wire.NodeRegisterInput{Code: r.docker.server().Wait("phone"), User: "alice"}},
		{"node.rename", wire.NodeRenameInput{Node: web, Name: "web-3"}},
		{"node.set-tags", wire.NodeTagsInput{Node: laptop, Tags: []string{"tag:server"}}},
		{"node.set-routes", wire.NodeRoutesInput{Node: web, Routes: []string{"10.0.0.0/24"}}},
		{"node.set-expiry", wire.NodeExpiryInput{Node: web}},
		{"node.expire", wire.NodeInput{Node: web}},
		{"node.delete", wire.NodeInput{Node: web}},
		{"policy.set", wire.PolicySetInput{Base: policy.Hash, Text: policy.Text + "\n// more\n"}},
		{"relays.apply", wire.RelaysInput{Relays: []wire.Relay{home}}},
		{"apikey.renew", wire.APIKeyInput{Force: true}},
	}
}

// somebody asks the server beside Darkpanel, as a person with a shell in its container does.
func (r *rig) somebody() hsapi.API {
	return hsapi.New(r.docker.srv.URL, r.docker.server().NewAPIKey(time.Hour), (&net.Dialer{}).DialContext)
}

// refuses checks that err has this code and says this.
func refuses(t *testing.T, what string, err error, code errcode.Code, words string) {
	t.Helper()
	if e := errcode.From(err); err == nil || e.Code != code || !strings.Contains(e.Detail, words) {
		t.Errorf("%s: %v, want %s with %q", what, err, code, words)
	}
}
