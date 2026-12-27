package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

const (
	// lockKey is the lock every mutating docker action takes.
	lockKey = "docker"
	// commitWait is how long the Engine may still commit a call whose answer was lost.
	commitWait = 2 * time.Minute
	// stopTimeout is how long the Engine waits for a container to stop before it kills it.
	stopTimeout = 10 * time.Second
)

// dk carries the module's host dependencies; tests replace them.
type dk struct{ d deps }

// deps are the host functions the module reaches through.
type deps struct {
	docker      dockerAPI
	lstat       func(name string) (fs.FileInfo, error)                                        // os.Lstat; Sys() is *syscall.Stat_t in production
	resolve     func(name string) (string, error)                                             // filepath.EvalSymlinks
	readFile    func(name string) ([]byte, error)                                             // os.ReadFile
	tryOpen     func(name string) error                                                       // tryOpen
	readRegular func(name string, limit int64) ([]byte, error)                                // readRegular
	firstIn     func(dir string) (string, error)                                              // firstIn
	secrets     func(ctx context.Context, env core.Env, containerID string) ([][]byte, error) // production: the source registered for the container's module
	statsGap    time.Duration                                                                 // between the two samples that a CPU use is worked out from
	startGap    time.Duration                                                                 // how long a started container has to run before an up or a restart takes it for running
	held        func(ctx context.Context, containerID string, volumes ...string) error        // backups.Held
	routes      func(netstat.Family) ([]netstat.Route, error)                                 // netstat.Routes
	addresses   func() ([]netstat.Address, error)                                             // netstat.Addresses
}

// signIns are the host's registry sign-ins during one call of an action.
func (k dk) signIns(env core.Env) *registryauth.Host {
	return registryauth.New(env, k.d.docker, k.d.lstat, k.d.readFile)
}

// dockerAPI is the part of the Engine API client the module uses.
type dockerAPI interface {
	Version(ctx context.Context) (dockerapi.VersionInfo, error)
	Info(ctx context.Context) (dockerapi.SystemInfo, error)
	ListContainers(ctx context.Context, o dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error)
	InspectContainer(ctx context.Context, id string) (dockerapi.ContainerJSON, error)
	StartContainer(ctx context.Context, id string) (bool, error)
	StopContainer(ctx context.Context, id string, timeout time.Duration) (bool, error)
	RestartContainer(ctx context.Context, id string, timeout time.Duration) error
	RemoveContainer(ctx context.Context, id string, o dockerapi.RemoveContainerOptions) error
	ListImages(ctx context.Context, o dockerapi.ListImagesOptions) ([]dockerapi.ImageSummary, error)
	InspectImage(ctx context.Context, ref string) (dockerapi.ImageInspect, error)
	InspectImageIdentity(ctx context.Context, ref string) (dockerapi.ImageInspect, error)
	TagImage(ctx context.Context, id, repo, tag string) error
	CheckAuth(ctx context.Context, auth dockerapi.RegistryAuth) error
	DistributionInspect(ctx context.Context, ref string, auth dockerapi.RegistryAuth) (dockerapi.Descriptor, error)
	PullImage(ctx context.Context, ref string, auth dockerapi.RegistryAuth) (pullStream, error)
	RemoveImage(ctx context.Context, ref string, o dockerapi.RemoveImageOptions) ([]dockerapi.ImageDeleteItem, error)
	ListNetworks(ctx context.Context, f dockerapi.Filters) ([]dockerapi.Network, error)
	InspectNetwork(ctx context.Context, id string) (dockerapi.Network, error)
	CreateNetwork(ctx context.Context, n dockerapi.NetworkCreate) (string, error)
	RemoveNetwork(ctx context.Context, id string) error
	ConnectNetwork(ctx context.Context, network, container string, ep *dockerapi.EndpointSettings) error
	DisconnectNetwork(ctx context.Context, network, container string, force bool) error
	ListVolumes(ctx context.Context, f dockerapi.Filters) ([]dockerapi.Volume, error)
	InspectVolume(ctx context.Context, name string) (dockerapi.Volume, error)
	CreateVolume(ctx context.Context, v dockerapi.VolumeCreate) (dockerapi.Volume, error)
	RemoveVolume(ctx context.Context, name string, force bool) error
	Logs(ctx context.Context, id string, o dockerapi.LogsOptions) (logStream, error)
	Stats(ctx context.Context, id string, stream bool) (statsStream, error)
	StatsOnce(ctx context.Context, id string) (dockerapi.Stats, error)
}

// pullStream yields the progress messages of an image pull.
type pullStream interface {
	Next() (dockerapi.PullMessage, error)
	Close() error
}

// logStream yields the frames of a container's log output.
type logStream interface {
	Next() (dockerapi.LogFrame, error)
	Close() error
}

// statsStream yields the resource-usage samples of a container.
type statsStream interface {
	Next() (dockerapi.Stats, error)
	Close() error
}

// dockerClient adapts the Engine client to dockerAPI.
type dockerClient struct{ *dockerapi.Client }

var _ dockerAPI = dockerClient{}

// PullImage starts a pull; a failure returns a nil interface, not the client's nil pointer inside one.
func (c dockerClient) PullImage(ctx context.Context, ref string, auth dockerapi.RegistryAuth) (pullStream, error) {
	s, err := c.Client.PullImage(ctx, ref, auth)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Logs opens a container's log output; a failure returns a nil interface, not the client's nil pointer inside one.
func (c dockerClient) Logs(ctx context.Context, id string, o dockerapi.LogsOptions) (logStream, error) {
	s, err := c.Client.Logs(ctx, id, o)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Stats opens a container's usage samples; a failure returns a nil interface, not the client's nil pointer inside one.
func (c dockerClient) Stats(ctx context.Context, id string, stream bool) (statsStream, error) {
	s, err := c.Client.Stats(ctx, id, stream)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// newDockerClient returns the Engine client for the socket; it opens no connection until a call.
func newDockerClient(socket string) dockerAPI { return dockerClient{dockerapi.New(socket)} }

// absentSocket is the socket a test binary dials instead of the host's. Test
// binaries that link the module, such as the controller's server tests, open a
// runtime that runs this module's preflight, and they must never reach the
// host's Docker daemon. A path that never exists makes every call fail as a
// missing socket.
const absentSocket = "/nonexistent/darkpanel/docker.sock"

// openFile is os.OpenFile; a test counts what is opened for reading.
var openFile = os.OpenFile

// lookAt has the type and size of the file at name from a descriptor that opens
// nothing (O_PATH): an open for reading reaches the driver of a device already,
// and some act on it. The caller closes the descriptor.
func lookAt(name string, flags int) (*os.File, fs.FileInfo, error) {
	f, err := openFile(name, unix.O_PATH|unix.O_CLOEXEC|flags, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// openSeen opens the regular file that lookAt has seen, which is not what
// stands at its name by now.
func openSeen(seen *os.File) (*os.File, error) {
	f, err := openFile("/proc/self/fd/"+strconv.Itoa(int(seen.Fd())), os.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	var pe *fs.PathError
	if errors.As(err, &pe) {
		pe.Path = seen.Name()
	}
	return f, err
}

// tryOpen is why Compose cannot read the env file at name, or the file a link
// there leads to. It reads nothing. A pipe or a device passes unopened, because
// Compose reads those as well.
func tryOpen(name string) error {
	seen, info, err := lookAt(name, 0)
	if err != nil {
		return err
	}
	defer func() { _ = seen.Close() }()
	switch {
	case info.IsDir():
		return &fs.PathError{Op: "read", Path: name, Err: unix.EISDIR}
	case !info.Mode().IsRegular():
		return nil
	}
	f, err := openSeen(seen)
	if err != nil {
		return err
	}
	return f.Close()
}

// readRegular is the content of the file at name, which has to be a regular
// one, not a link, of at most limit bytes.
func readRegular(name string, limit int64) ([]byte, error) {
	seen, info, err := lookAt(name, unix.O_NOFOLLOW)
	if err != nil {
		return nil, err
	}
	defer func() { _ = seen.Close() }()
	refused := fmt.Errorf("docker: %s is not a regular file of at most %d bytes", name, limit)
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, refused
	}
	f, err := openSeen(seen)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	// The file can have grown since.
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, refused
	}
	return data, err
}

// firstIn is the name of an entry of dir, "" for an empty directory.
func firstIn(dir string) (string, error) {
	f, err := openFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	names, err := f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return names[0], nil
}

// productionDK wires the module to the host's Docker daemon and file system.
func productionDK() dk {
	socket := dockerapi.DefaultSocket
	if testing.Testing() {
		socket = absentSocket
	}
	client := newDockerClient(socket)
	return dk{d: deps{
		docker:      client,
		lstat:       os.Lstat,
		resolve:     filepath.EvalSymlinks,
		readFile:    os.ReadFile,
		tryOpen:     tryOpen,
		readRegular: readRegular,
		firstIn:     firstIn,
		secrets:     logSecretRegistry.secretsVia(client),
		statsGap:    time.Second,
		startGap:    5 * time.Second,
		held:        backups.Held,
		routes:      netstat.Routes,
		addresses:   netstat.Addresses,
	}}
}
