package main

import (
	"context"
	"crypto/x509"
	"errors"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/agent/daemon"
	"github.com/darkraise/darkpanel/internal/cli"
	"github.com/darkraise/darkpanel/internal/core/secret"
	"github.com/darkraise/darkpanel/internal/modules/wireguard"
	"github.com/darkraise/darkpanel/internal/transport"
)

func TestAgentWireGuardCommand(t *testing.T) {
	s := fakeAgent(t, 0)
	oldUp, oldDown, oldCredentials := wireguardUp, wireguardDown, agentCredentials
	t.Cleanup(func() { wireguardUp, wireguardDown, agentCredentials = oldUp, oldDown, oldCredentials })
	const hostID = "01HZY5S4ZK8V3J1M2N3P4Q5R6S"
	var calls []string
	var result error
	wireguardUp = func(_ context.Context, name string, h wireguard.Host) error {
		calls = append(calls, "up "+name)
		if h.ID != hostID || h.Log == nil {
			t.Errorf("up knows the host %+v", h)
		}
		if _, err := h.Sealer.Open("x", mustSeal(t, s.layout.Paths.AgentKey)); err != nil {
			t.Errorf("up has another key than the agent's: %v", err)
		}
		return result
	}
	wireguardDown = func(_ context.Context, name string, log *slog.Logger) error {
		calls = append(calls, "down "+name)
		if log == nil {
			t.Error("down has no journal")
		}
		return result
	}
	agentCredentials = func(dir string) (*daemon.Credentials, error) {
		if dir != s.layout.Paths.AgentTLSDir {
			t.Errorf("the certificate is looked for in %s", dir)
		}
		uri, err := url.Parse(transport.HostURI(hostID))
		return &daemon.Credentials{Cert: &x509.Certificate{URIs: []*url.URL{uri}}}, err
	}
	key := s.layout.Paths.AgentKey
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}

	// Without the agent's key the network cannot come up, and none is made; a
	// stop needs no key.
	if out, code := runArgs("agent", "wireguard", "up", "office"); code != cli.ExitError || !strings.Contains(out, key) || len(calls) != 0 {
		t.Errorf("up without a key: exit %d, calls %q: %s", code, calls, out)
	}
	if _, err := os.Stat(key); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("up made a key: %v", err)
	}
	if out, code := runArgs("agent", "wireguard", "down", "office"); code != cli.ExitOK {
		t.Errorf("down without a key: exit %d: %s", code, out)
	}
	if _, err := secret.LoadOrCreateKey(key); err != nil {
		t.Fatal(err)
	}
	if out, code := runArgs("agent", "wireguard", "up", "office"); code != cli.ExitOK {
		t.Errorf("up: exit %d: %s", code, out)
	}
	if want := []string{"down office", "up office"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
	if s.systemdCalls != 0 {
		t.Error("a command of a unit asked systemd")
	}
	if _, err := os.Stat(s.layout.Paths.AgentDB()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a command of a unit opened the agent's database: %v", err)
	}

	result = errors.New("51820/udp is in use")
	for _, verb := range []string{"up", "down"} {
		if out, code := runArgs("agent", "wireguard", verb, "office"); code != cli.ExitError || !strings.Contains(out, "51820/udp is in use") {
			t.Errorf("a failed %s: exit %d: %s; want 1 with the cause", verb, code, out)
		}
		calls = nil
		if out, code := runArgs("agent", "wireguard", verb, "../office"); code != cli.ExitUsage || len(calls) != 0 {
			t.Errorf("%s ../office: exit %d, calls %q: %s; want 2 and nothing called", verb, code, calls, out)
		}
		geteuid = func() int { return 1000 }
		if out, code := runArgs("agent", "wireguard", verb, "office"); code != cli.ExitUsage || len(calls) != 0 || !strings.Contains(out, "root") {
			t.Errorf("%s without root: exit %d, calls %q: %s; want 2 and nothing called", verb, code, calls, out)
		}
		geteuid = func() int { return 0 }
	}
	if out, code := runArgs("agent", "--help"); code != cli.ExitOK || strings.Contains(out, "wireguard") {
		t.Errorf("the help of agent shows the command: exit %d\n%s", code, out)
	}
}

// mustSeal seals a value with the agent's key at path.
func mustSeal(t *testing.T, path string) []byte {
	t.Helper()
	key, err := secret.LoadKey(path)
	if err != nil {
		t.Fatal(err)
	}
	sealer, err := secret.NewSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	b, err := sealer.Seal("x", []byte("y"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}
