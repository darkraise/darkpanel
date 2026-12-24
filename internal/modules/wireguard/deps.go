package wireguard

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/daemon"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/subnets"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// host is what the reads and changes of this module work on; tests replace it.
type host struct {
	boot
	root       string // "/" but in tests
	list       func() ([]string, error)
	cut        func(name string, gone []wg.Key) error
	sockets    func() ([]netstat.Socket, error)
	interfaces func() ([]netstat.Interface, error)
	addresses  func() ([]netstat.Address, error)
	routes     func(netstat.Family) ([]netstat.Route, error)
	route      func(netstat.RouteQuery) (netstat.Route, error)
	docker     subnets.Networks
	held       func(rules []model.Rule, prefix string) (firewall.Held, error)
	admits     func(ctx context.Context, env core.Env, proto string, from netip.Addr, port uint16) (bool, error)
	pid        int                    // of the agent
	controller func() (string, error) // the address and port that the agent dials, empty while it is not enrolled
}

func production() host {
	return host{
		boot: onHost, root: "/", list: wg.List, cut: wg.Cut,
		sockets: netstat.Sockets, interfaces: netstat.Interfaces, addresses: netstat.Addresses, routes: netstat.Routes, route: netstat.RouteGet,
		docker: dockerapi.New(dockerapi.DefaultSocket), held: firewall.HeldRules, admits: firewall.Admits,
		pid: os.Getpid(), controller: controllerAddress,
	}
}

func controllerAddress() (string, error) {
	c, err := daemon.LoadCredentials(paths.Production().AgentTLSDir)
	if errors.Is(err, daemon.ErrNotEnrolled) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return c.Controller.Address, nil
}

// text is what the file name holds, empty for one that cannot be read.
func (h host) text(name string) string {
	b, _ := os.ReadFile(filepath.Join(h.root, name)) //nolint:gosec // G304: the module names its files itself
	return string(b)
}

func (h host) has(name string) bool {
	_, err := os.Lstat(filepath.Join(h.root, name))
	return err == nil
}

// dockerTime is how long Docker may take to name its networks. A read of the
// host has ten seconds in all.
const dockerTime = 3 * time.Second

// dockerNetworks asks Docker for its networks, and says whether it is there.
// One that somebody has stopped is silent: the question would start it.
func (h host) dockerNetworks(ctx context.Context, env core.Env) (state string, networks listed) {
	if errors.Is(firewall.MayAskDocker(ctx, env.Units), firewall.ErrDockerStopped) {
		return mesh.DockerSilent, nil
	}
	ctx, cancel := context.WithTimeout(ctx, dockerTime)
	defer cancel()
	networks, err := h.docker.ListNetworks(ctx, nil)
	switch {
	case err == nil:
		return mesh.DockerPresent, networks
	case errors.Is(err, dockerapi.ErrUnavailable) && errors.Is(err, fs.ErrNotExist):
		return mesh.DockerAbsent, nil
	}
	return mesh.DockerSilent, nil
}

// listed are networks that Docker has named already.
type listed []dockerapi.Network

func (l listed) ListNetworks(context.Context, dockerapi.Filters) ([]dockerapi.Network, error) {
	return l, nil
}
