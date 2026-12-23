//go:build harness

package harness

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aead.dev/minisign"
	"github.com/tailscale/hujson"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/derp/artifact"
	"github.com/darkraise/darkpanel/internal/modules/derp/artifact/download"
	"github.com/darkraise/darkpanel/internal/modules/headscale"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi/fake"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi/hsapitest"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/update"
	"github.com/darkraise/darkpanel/internal/update/trustedkeys"
	"github.com/darkraise/darkpanel/test/harness/release"
)

func TestM14hUnitTakenBack(t *testing.T) {
	refused := &core.ErrorDetail{Code: "core.child_failed", Message: "step cert: npm.certificate_failed: Let's Encrypt did not issue a certificate"}
	for _, tc := range []struct {
		name string
		ch   Change
		want string // "" accepts
	}{
		{"steps taken back", Change{State: core.StateReverted, Error: refused}, ""},
		{"nothing to take back", Change{State: core.StateFailed, Error: refused}, ""},
		{"in doubt", Change{State: core.StateNeedsRepair, Error: refused}, "ended needs_repair"},
		{"completed", Change{State: core.StateCompleted}, "ended completed"},
		{"another reason", Change{State: core.StateFailed, Error: &core.ErrorDetail{Code: "host.offline"}}, "want one with"},
		{"no reason", Change{State: core.StateFailed}, "want one with"},
	} {
		err := m14hxTakenBack(tc.ch, "npm.certificate_failed")
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestM14hUnitHardened(t *testing.T) {
	inspect := `[{"Config": {"Image": "` + headscale.Image + `", "User": "65532:65532"}, "HostConfig": {"ReadonlyRootfs": true, "CapDrop": ["ALL"],
		"SecurityOpt": ["no-new-privileges"], "PortBindings": {}, "RestartPolicy": {"Name": "unless-stopped"},
		"LogConfig": {"Type": "json-file", "Config": {"max-file": "3", "max-size": "10m"}}}}]`
	process := "Name:\theadscale\nUid:\t65532\t65532\t65532\t65532\nCapEff:\t0000000000000000\nCapBnd:\t0000000000000000\nNoNewPrivs:\t1\nSeccomp:\t2\n"
	if err := m14hxHardened(inspect, process); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ from, to, want string }{
		{"@sha256:", "@sha512:", "image"},
		{`"65532:65532"`, `""`, "user"},
		{`"ReadonlyRootfs": true`, `"ReadonlyRootfs": false`, "read-only root"},
		{`["ALL"]`, `null`, "capabilities"},
		{`["no-new-privileges"]`, `[]`, "security options"},
		{`"PortBindings": {}`, `"PortBindings": {"8080/tcp": [{"HostPort": "8080"}]}`, "published ports"},
		{`"max-file": "3"`, `"max-file": "30"`, "log's limit"},
		{"Uid:\t65532\t65532", "Uid:\t0\t0", "Uid"},
		{"CapBnd:\t0000000000000000", "CapBnd:\t00000000a80425fb", "CapBnd"},
		{"NoNewPrivs:\t1", "NoNewPrivs:\t0", "NoNewPrivs"},
	} {
		if strings.Count(inspect+process, tc.from) != 1 {
			t.Fatalf("%q does not stand once in what is accepted", tc.from)
		}
		err := m14hxHardened(strings.Replace(inspect, tc.from, tc.to, 1), strings.Replace(process, tc.from, tc.to, 1))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("with %q: %v, want an error about its %s", tc.to, err, tc.want)
		}
	}
}

func TestM14hUnitPolicy(t *testing.T) {
	const policy = `// Written by Darkpanel.
{
	"tagOwners": {"tag:server": []},
	// Keep a device's addresses.
	"nodeAttrs": [{"target": ["autogroup:member", "autogroup:tagged"], "attr": ["cache-network-maps"]}],
}
`
	without := m14hxWithout(policy, m14hCacheLine)
	if plain, err := hujson.Standardize([]byte(without)); err != nil || bytes.Contains(plain, []byte("nodeAttrs")) || !bytes.Contains(plain, []byte("tag:server")) {
		t.Errorf("without its line the policy is %s (%v), want the rest of it", plain, err)
	}
	if plain, err := hujson.Standardize([]byte(m14hOpen)); err != nil || !bytes.Contains(plain, []byte(m14hCacheLine)) {
		t.Errorf("the open policy is %s (%v), want one with the line", plain, err)
	}
}

func TestM14hUnitWho(t *testing.T) {
	at := time.Now()
	laptop := wire.Node{ID: "2", Name: "laptop", User: "alice", Addresses: []string{"100.64.0.2"}, NodeKey: "nodekey:b"}
	host := wire.Node{ID: "1", Name: "web", Tags: []string{"tag:server"}, Addresses: []string{"100.64.0.1"}, NodeKey: "nodekey:a"}
	who := m14hxWho([]wire.Node{laptop, host})
	seen := laptop
	seen.Online, seen.LastSeen = true, &at
	if again := m14hxWho([]wire.Node{host, seen}); again != who {
		t.Errorf("the same devices are\n%s\nand\n%s", who, again)
	}
	laptop.NodeKey = "nodekey:c"
	if other := m14hxWho([]wire.Node{host, laptop}); other == who {
		t.Errorf("a device that signed in again reads as before: %s", other)
	}
}

func TestM14hUnitLink(t *testing.T) {
	const shown = "\nTo authenticate, visit:\n\n\thttps://hs.example.test/register/hskey-authreq-XR9SysqAKxD1vj5r28dbaP-X\n\n"
	if got := m14hLink.FindString(shown); got != "https://hs.example.test/register/hskey-authreq-XR9SysqAKxD1vj5r28dbaP-X" {
		t.Errorf("the link is %q", got)
	}
	if got := m14hLink.FindString("To authenticate, visit:\n\n\thttps://login.tailscale.com/a/b\n"); got != "" {
		t.Errorf("the link of another server is taken: %q", got)
	}
}

func TestM14hUnitRelay(t *testing.T) {
	const derpMap = `{"Regions": {"1": {"RegionID": 1, "Nodes": [{"HostName": "derp1f.tailscale.com"}, {"HostName": "derp1g.tailscale.com"}]},
		"900": {"RegionID": 900, "Nodes": [{"Name": "900a", "HostName": "198.18.0.10", "CertName": "sha256-raw:ab"}]}}}`
	if host, pin, err := m14hxRelay(derpMap, "900"); err != nil || host != "198.18.0.10" || pin != "sha256-raw:ab" {
		t.Errorf("region 900 is at %q with %q, %v", host, pin, err)
	}
	if host, pin, err := m14hxRelay(derpMap, "901"); err != nil || host != "" || pin != "" {
		t.Errorf("a region that is not there is at %q with %q, %v", host, pin, err)
	}
	for _, bad := range []struct{ text, region string }{{derpMap, "1"}, {"tailscaled is starting", "900"}} {
		if _, _, err := m14hxRelay(bad.text, bad.region); err == nil {
			t.Errorf("region %s of %.40q was taken for a relay", bad.region, bad.text)
		}
	}
}

// TestM14hUnitForward asks the module's stand-in for a server everything the client asks, through the port that the step
// contract opens to the real one.
func TestM14hUnitForward(t *testing.T) {
	s := fake.New()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	var d net.Dialer
	hsapitest.Run(t, m14hForward(t, d.DialContext, srv.Listener.Addr().String()), s.NewAPIKey(time.Hour))
}

// TestM14hUnitDerperRelease reads derper out of the release as the agent does that installs a DERP server.
func TestM14hUnitDerperRelease(t *testing.T) {
	dir := t.TempDir()
	darkpanel, derper := filepath.Join(dir, "darkpanel-"+versionN), filepath.Join(dir, artifact.BinaryName(artifact.DerperVersion, "amd64"))
	for path, text := range map[string]string{darkpanel: "darkpanel", derper: "a derper"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := m14hDerperRelease(dir, darkpanel, derper)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.FileServer(http.Dir(filepath.Dir(files))))
	t.Cleanup(srv.Close)
	key, err := release.LoadKey(harnessKey)
	if err != nil {
		t.Fatal(err)
	}
	pub := key.Public().(minisign.PublicKey)
	src := download.Source{Client: srv.Client(), BaseURL: srv.URL, Keys: []trustedkeys.Key{{ID: fmt.Sprintf("%016X", pub.ID()), PublicKey: pub.String()}},
		Releases: update.NewIndexSource(srv.URL, srv.Client(), core.SystemClock{}).Releases}
	bin, _, err := download.Fetch(t.Context(), src, versionN, artifact.DerperVersion, "amd64")
	if err != nil || string(bin) != "a derper" {
		t.Errorf("the agent reads %q, %v, want derper", bin, err)
	}
}

// TestM14hUnitNginx holds the user guide's nginx example to the one that the step own-proxy runs.
func TestM14hUnitNginx(t *testing.T) {
	page, err := os.ReadFile("../../docs/user/modules/headscale.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(page), "```nginx\n")
	if !found {
		t.Skip("the guide has no nginx example")
	}
	if block, _, _ := strings.Cut(rest, "```"); block != m14hNginx {
		t.Errorf("the guide's nginx example is\n%s\nand the harness runs\n%s", block, m14hNginx)
	}
}
