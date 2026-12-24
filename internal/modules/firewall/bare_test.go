package firewall

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/conf"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// brDeps are the dependencies of a bare read of h: Docker's networks and one
// container, a socket of Redis on every address, and nothing the bare read
// must not touch.
func brDeps(h *fakeHost, d dockerAPI) deps {
	return deps{
		root: h.root, readConfig: conf.Read, docker: d,
		readLoaded: func(context.Context, core.Env) (fwstate.Loaded, error) { return h.loaded, h.loadErr },
		predict: func(fwstate.Config, fwstate.Loaded, fwstate.Transition) (fwstate.Loaded, error) {
			return h.loaded, h.predictErr
		},
		compare: func(_, _ fwstate.Loaded, _ func(fwstate.Family, string, string) bool) []fwstate.ChainDiff {
			return h.diffs
		},
		sockets: func() ([]netstat.Socket, error) {
			return []netstat.Socket{xvSocket(netstat.ProtoTCP, "[::]:6379", "redis-server")}, nil
		},
		interfaces: func() ([]netstat.Interface, error) { return xvIfaces(), nil },
		wireguards: func() ([]wg.Device, error) { return nil, nil },
		routes:     xvRoutes,
		routeGet:   func(netstat.RouteQuery) (netstat.Route, error) { return netstat.Route{}, netstat.ErrNoRoute },
		shieldsUp:  func(context.Context) (bool, bool, error) { return false, false, nil },
	}
}

// brNoUFW is a host on which nothing filters and no file of UFW is. Compared
// with a configuration all the same, its rules would differ.
func brNoUFW(t *testing.T) *fakeHost {
	t.Helper()
	h := newFakeHost(t)
	for _, dir := range []string{"etc", "usr"} {
		if err := os.RemoveAll(filepath.Join(h.root, dir)); err != nil {
			t.Fatal(err)
		}
	}
	h.loaded = fwstate.Loaded{V4: &netfilter.Ruleset{}, V6: &netfilter.Ruleset{}}
	h.diffs = []fwstate.ChainDiff{{Family: fwstate.V4, Table: "filter", Chain: "INPUT"}}
	return h
}

// brView reads h bare. The module's own tables may not exist where it is off,
// so there is no database.
func brView(t *testing.T, h *fakeHost, d dockerAPI) ExposureView {
	t.Helper()
	env := h.env()
	env.DB = nil
	v, err := fw{d: brDeps(h, d)}.bareExposure(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func brWeb() *fakeDocker {
	d := newFakeDocker()
	d.containers = []dockerapi.ContainerJSON{dfContainer("web", nil,
		map[string][]dockerapi.PortBinding{"80/tcp": {{HostIP: "0.0.0.0", HostPort: "8080"}}}, map[string]*dockerapi.EndpointSettings{"bridge": dfEndpoint("172.17.0.2", "")})}
	return d
}

// TestBareExposure: a host whose firewall module does not answer has the same
// rows and defaults, from its loaded rules, its sockets and Docker.
func TestBareExposure(t *testing.T) {
	const open = "v4 open open, v6 open open"
	ufwBinary := func(h *fakeHost) { h.writeFile(ufwPath, []byte("#!/usr/bin/python3\n")) }
	closed := fwstate.Loaded{Variant: "nft", V4: fhParse(t, fhSave), V6: fhParse(t, fhSave)}
	redis := []string{"tcp 0.0.0.0:6379 open policy", "tcp :::6379 open policy", "tcp 0.0.0.0:8080 open policy"}
	for _, tt := range []struct {
		name     string
		host     func(t *testing.T) *fakeHost
		ufw      string
		rows     []string
		defaults string
		notes    []string
	}{
		{"UFW was never there", brNoUFW, "missing", redis, open, nil},
		{"UFW is gone and has left its files", func(t *testing.T) *fakeHost {
			h := brNoUFW(t)
			s := fhState{Enabled: true, LogLevel: "low", IPv6: true, Input: "DROP", Output: "ACCEPT", Forward: "DROP"}
			h.setState(s)
			h.writeFile("/etc/ufw/before.init", []byte("#!/bin/sh\n"))
			if err := os.Chmod(filepath.Join(h.root, "/etc/ufw/before.init"), 0o700); err != nil { //nolint:gosec // G302: UFW runs an executable before.init
				t.Fatal(err)
			}
			return h
		}, "missing", redis, open, nil},
		{"UFW without its settings", func(t *testing.T) *fakeHost {
			h := brNoUFW(t)
			ufwBinary(h)
			return h
		}, "missing", redis, open, nil},
		{"UFW is off", func(t *testing.T) *fakeHost {
			h := newFakeHost(t)
			ufwBinary(h)
			s := h.state()
			s.Enabled = false
			h.setState(s)
			h.loaded = fwstate.Loaded{V4: &netfilter.Ruleset{}, V6: &netfilter.Ruleset{}}
			return h
		}, "off", redis, open, nil},
		{"UFW is on", func(t *testing.T) *fakeHost {
			h := newFakeHost(t)
			ufwBinary(h)
			h.loaded = closed
			h.diffs = []fwstate.ChainDiff{{Family: fwstate.V4, Table: "filter", Chain: "ufw-user-input", OnlyB: []string{"k"}}}
			return h
		}, "on", []string{"tcp 0.0.0.0:6379 refused policy", "tcp :::6379 refused policy", "tcp 0.0.0.0:8080 refused policy"}, "v4 refused refused, v6 refused refused",
			[]string{"out of sync"}},
		{"rules that cannot be read", func(t *testing.T) *fakeHost {
			h := brNoUFW(t)
			h.loaded.Unsupported, h.loaded.Refuses = []string{"a set made by hand"}, []fwstate.Refusal{{Hook: "ip input"}, {Hook: "ip6 input", Trusts: []string{"lo"}}}
			return h
		}, "missing", nil, "v4 refused unknown, v6 refused unknown", []string{"a set made by hand"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := brView(t, tt.host(t), brWeb())
			if v.UFW != tt.ufw || xvDefaults(v) != tt.defaults || v.DockerUnavailable != "" {
				t.Errorf("ufw %q, defaults %q, dockerUnavailable %q; want %q, %q and Docker", v.UFW, xvDefaults(v), v.DockerUnavailable, tt.ufw, tt.defaults)
			}
			xvWantLines(t, xvStrangers(v.Rows), tt.rows)
			if len(v.Notes) != len(tt.notes) || len(v.Notes) > 0 && !strings.Contains(v.Notes[0], tt.notes[0]) {
				t.Errorf("notes %q, want %q", v.Notes, tt.notes)
			}
		})
	}
}

// TestBareExposureWithoutDocker: Docker costs its published ports alone, also
// when it fails, and it may not use up the time of the whole read.
func TestBareExposureWithoutDocker(t *testing.T) {
	rows := []string{"tcp 0.0.0.0:6379 open policy", "tcp :::6379 open policy"}
	unreachable, broken := newFakeDocker(), newFakeDocker()
	unreachable.err, broken.err = dockerapi.ErrUnavailable, errors.New("dockerapi: GET /networks: 500")
	slow := &xvSlowDocker{fakeDocker: newFakeDocker()}
	for _, tt := range []struct {
		d    dockerAPI
		want string
	}{{unreachable, dfUnreachable}, {broken, "dockerapi: GET /networks: 500"}, {slow, "Docker did not answer in time"}} {
		v := brView(t, brNoUFW(t), tt.d)
		if v.DockerUnavailable != tt.want || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], tt.want) {
			t.Errorf("dockerUnavailable %q, notes %q; want %q", v.DockerUnavailable, v.Notes, tt.want)
		}
		xvWantLines(t, xvStrangers(v.Rows), rows)
	}
	if slow.given <= 0 || slow.given > exposureDaemon {
		t.Errorf("Docker had %s to answer, want at most %s", slow.given, exposureDaemon)
	}
}

// TestBareExposureOnPrivateNetworks: without the module's settings the
// default private ranges count.
func TestBareExposureOnPrivateNetworks(t *testing.T) {
	v := brView(t, brNoUFW(t), brWeb())
	var ranges []string
	for _, c := range v.Rows[0].Classes {
		if c.Range != "" {
			ranges = append(ranges, c.Range)
		}
	}
	if want := []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10"}; !slices.Equal(ranges, want) {
		t.Errorf("private ranges %q, want %q", ranges, want)
	}
}

// TestBareExposureOfThisHost: the exported function reads the host it runs on
// bare. To its runner no program is installed, which the module's own reader
// takes for an error, and it asks for no rules of a variant that is not there.
// UFW's files and the list of the legacy tables are root's.
func TestBareExposureOfThisHost(t *testing.T) {
	var ran []string
	env := newFakeHost(t).env()
	env.DB = nil
	env.Exec = ayRunner(func(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
		ran = append(ran, strings.Join(append([]string{cmd.Path}, cmd.Args...), " "))
		return core.CmdResult{}, &fs.PathError{Op: "fork/exec", Path: cmd.Path, Err: fs.ErrNotExist}
	})
	v, err := BareExposure(t.Context(), env)
	if err != nil && !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
	if err == nil && (v.Rows == nil || len(v.Defaults) != 2) {
		t.Errorf("view %+v, want rows and the defaults of both families", v)
	}
	if i := slices.IndexFunc(ran, func(c string) bool { return strings.Contains(c, "-nft-save") }); i >= 0 {
		t.Errorf("ran %q without iptables-nft", ran[i])
	}
}

func TestBareExposureErrors(t *testing.T) {
	h := brNoUFW(t)
	h.loadErr = errors.New("loaded: no permission")
	if _, err := (fw{d: brDeps(h, brWeb())}).bareExposure(context.Background(), h.env()); err == nil || !strings.Contains(err.Error(), "no permission") {
		t.Errorf("err = %v, want the read failure", err)
	}
	h = newFakeHost(t)
	h.writeFile(ufwPath, nil)
	if err := os.Remove(filepath.Join(h.root, "/etc/ufw/user.rules")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(h.root, "/etc/ufw/user.rules"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := (fw{d: brDeps(h, brWeb())}).bareExposure(context.Background(), h.env()); err == nil || !strings.Contains(err.Error(), "/etc/ufw/user.rules") {
		t.Errorf("err = %v, want the file that cannot be read", err)
	}
}
