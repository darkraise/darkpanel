package headscale

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/link"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/subnets"
)

// dockerAPI is the part of the Docker Engine that the module uses.
type dockerAPI interface {
	engine.API
	registryauth.Engine
	subnets.Networks
	InspectNetwork(ctx context.Context, id string) (dockerapi.Network, error)
	CreateNetwork(ctx context.Context, n dockerapi.NetworkCreate) (string, error)
	RemoveNetwork(ctx context.Context, id string) error
	InspectVolume(ctx context.Context, name string) (dockerapi.Volume, error)
	CreateVolume(ctx context.Context, v dockerapi.VolumeCreate) (dockerapi.Volume, error)
	RemoveVolume(ctx context.Context, name string, force bool) error
	ListContainers(ctx context.Context, o dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error)
	InspectContainer(ctx context.Context, id string) (dockerapi.ContainerJSON, error)
	CreateContainer(ctx context.Context, cfg dockerapi.ContainerCreate) (string, error)
	StartContainer(ctx context.Context, id string) (bool, error)
	StopContainer(ctx context.Context, id string, timeout time.Duration) (bool, error)
	RestartContainer(ctx context.Context, id string, timeout time.Duration) error
	RemoveContainer(ctx context.Context, id string, o dockerapi.RemoveContainerOptions) error
	CopyFromContainer(ctx context.Context, id, path string) (io.ReadCloser, error)
	CopyToContainer(ctx context.Context, id, path string, archive io.Reader) error
	ExecAttach(ctx context.Context, container string, ec dockerapi.ExecCreate, stdin io.Reader, stdout io.Writer) (exitCode int, stderrTail []byte, err error)
	InspectImage(ctx context.Context, ref string) (dockerapi.ImageInspect, error)
	// Pull returns once the image is there. Its error is the registry's, which may repeat the password of auth.
	Pull(ctx context.Context, ref string, auth dockerapi.RegistryAuth) error
	// LogTail is the end of a container's log, its two streams together.
	LogTail(ctx context.Context, id string) ([]byte, error)
}

// deps is what the module reaches beside core.Env; tests replace it.
type deps struct {
	docker dockerAPI
	// lstat and readFile find the host's registry sign-ins.
	lstat    func(string) (fs.FileInfo, error)
	readFile func(string) ([]byte, error)
	// copies is the directory of copiesDir.
	copies string
	// base is where the server at an address of its network listens, and dial how the module gets there.
	base       func(address netip.Addr) string
	dial       func(ctx context.Context, network, address string) (net.Conn, error)
	relayList  func(ctx context.Context) ([]byte, error)
	look       func(ctx context.Context, name string) (addrs []netip.Addr, cloudflare bool, err error)
	routes     func(netstat.Family) ([]netstat.Route, error)
	interfaces func() ([]netstat.Interface, error)
	// sources are the addresses that this host's packets to the internet leave from.
	sources func() []netip.Addr
	// linkViaTailnet reports whether the agent reaches its controller at an address of a tailnet.
	linkViaTailnet func() (bool, error)
	// held refuses while a backup run or a restore keeps container stopped or works on one of volumes.
	held func(ctx context.Context, container string, volumes ...string) error
	// healthWait is how long a server may take to answer after its container started, asked every healthPoll.
	healthWait, healthPoll time.Duration
	// answerWait is how long a change waits for a silent server to say what became of it, and lastLook how much later it
	// looks once more.
	answerWait, lastLook time.Duration
}

func production() deps {
	return deps{
		docker:    dockerClient{dockerapi.New(dockerapi.DefaultSocket)},
		lstat:     os.Lstat,
		readFile:  os.ReadFile,
		copies:    copiesDir,
		base:      func(a netip.Addr) string { return "http://" + net.JoinHostPort(a.String(), strconv.Itoa(serverPort)) },
		dial:      (&net.Dialer{}).DialContext,
		relayList: fetchRelays, look: control.Look, routes: netstat.Routes, interfaces: netstat.Interfaces, sources: internetSources,
		linkViaTailnet: func() (bool, error) { return link.ControllerAtTailnet(paths.Production().AgentTLSDir) },
		held:           backups.Held,
		healthWait:     time.Minute, healthPoll: 250 * time.Millisecond, answerWait: 20 * time.Second, lastLook: 2 * time.Second,
	}
}

type dockerClient struct{ *dockerapi.Client }

func (c dockerClient) Pull(ctx context.Context, ref string, auth dockerapi.RegistryAuth) error {
	s, err := c.PullImage(ctx, ref, auth)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	for {
		if _, err := s.Next(); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
	}
}

func (c dockerClient) LogTail(ctx context.Context, id string) ([]byte, error) {
	const lines, most = "20", 64 << 10
	s, err := c.Logs(ctx, id, dockerapi.LogsOptions{Tail: lines, Stdout: true, Stderr: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	var out []byte
	for {
		f, err := s.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		if out = append(out, f.Data...); len(out) > most {
			out = out[len(out)-most:]
		}
	}
}

// fetchRelays reads Tailscale's relay list.
func fetchRelays(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, relayList, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, DisableKeepAlives: true}}
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("headscale: read the relay list: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("headscale: read the relay list: %s", res.Status)
	}
	list, err := io.ReadAll(io.LimitReader(res.Body, maxRelayFile))
	if err != nil {
		return nil, fmt.Errorf("headscale: read the relay list: %w", err)
	}
	return list, nil
}

// internetSources asks the kernel about an address of the documentation ranges, which stands for any of the internet.
func internetSources() []netip.Addr {
	var out []netip.Addr
	for _, dst := range []string{"198.51.100.1", "2001:db8:ffff::1"} {
		if r, err := netstat.RouteGet(netstat.RouteQuery{Dst: netip.MustParseAddr(dst)}); err == nil && r.PrefSrc.IsValid() {
			out = append(out, r.PrefSrc)
		}
	}
	return out
}
