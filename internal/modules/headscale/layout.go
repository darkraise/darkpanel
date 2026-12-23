package headscale

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// What the module makes in Docker.
const (
	containerName = "darkpanel-headscale"
	networkName   = "darkpanel-headscale"
	volumeName    = "darkpanel-headscale-data"
)

const (
	serverPort = 8080
	// serverUser is who the server is in its container. It may write below data alone, so that it cannot change its own
	// configuration.
	serverUser = 65532

	// volumePath is where the server finds the volume, and the rest are names in it.
	volumePath    = "/var/lib/headscale"
	dataDir       = "data/"
	configDir     = "config/"
	configFile    = configDir + "config.yaml"
	relaysFile    = configDir + "relays-tailscale.yaml"
	ownRelaysFile = configDir + "relays-own.yaml"
	markerFile    = configDir + "darkpanel.json"
	defaultBase   = "tailnet.internal"
	maxMarker     = 128 << 10
	maxRelayFile  = 1 << 20
	networkBits   = 28
	stopGrace     = 30 * time.Second
	configMode    = 0o444
)

// networkPools are the ranges that the server's network is taken from.
var networkPools = []netip.Prefix{netip.MustParsePrefix("172.31.254.0/24"), netip.MustParsePrefix("192.168.254.0/24")}

// configText is the server's configuration. It has no trusted_proxies, with which this release believes a header that
// anybody can send. The update_frequency is that of the relays: with each update every connected device also stores the
// present access rules, those it goes by when it restarts while the server is down.
const configText = `server_url: https://<domain>
listen_addr: 0.0.0.0:8080
metrics_listen_addr: ""
grpc_listen_addr: 127.0.0.1:50443
noise: {private_key_path: /var/lib/headscale/data/noise_private.key}
prefixes: {v4: 100.64.0.0/10, v6: "fd7a:115c:a1e0::/48", allocation: sequential}
database: {type: sqlite, sqlite: {path: /var/lib/headscale/data/db.sqlite, write_ahead_log: true}}
policy: {mode: database}
derp: {server: {enabled: false}, urls: [], paths: [/var/lib/headscale/config/relays-tailscale.yaml, /var/lib/headscale/config/relays-own.yaml], auto_update_enabled: true, update_frequency: 1h}
dns: {magic_dns: true, base_domain: <base domain>, override_local_dns: false}
node: {expiry: 0s, ephemeral: {inactivity_timeout: 30m}}
unix_socket: /tmp/headscale.sock
unix_socket_permission: "0700"
disable_check_updates: true
logtail: {enabled: false}
log: {level: warn, format: json}
`

// serverName reports whether s is a lower-case DNS name with at least two labels.
func serverName(s string) bool {
	origin, err := control.ParseServer("https://" + s)
	return err == nil && origin == "https://"+s && !strings.Contains(s, ":")
}

// marker says on the volume whose data it holds and which relays its devices use, for a server that is deployed on it
// again.
type marker struct {
	Domain     string           `json:"domain"`
	BaseDomain string           `json:"baseDomain"`
	Version    string           `json:"version"`
	Relays     wire.RelaysInput `json:"relays"`
}

var releaseForm = lazyregexp.New(`^(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})$`)

// readMarker reads what an earlier server left on a volume, which anybody who restored the volume may have written. In
// place of relays that a server could not run with, its devices use Tailscale's.
func readMarker(text []byte) (marker, error) {
	var m marker
	if err := json.Unmarshal(text, &m); err != nil {
		return marker{}, errors.New("headscale: the volume does not say whose data it holds")
	}
	if !serverName(m.Domain) || !serverName(m.BaseDomain) || !releaseForm.MatchString(m.Version) {
		return marker{}, errors.New("headscale: the volume says something else than whose data it holds")
	}
	if checkRelays(m.Relays) != nil {
		m.Relays = wire.RelaysInput{Tailscale: true}
	}
	return m, nil
}

// minorOf splits a release into its major and its minor number.
func minorOf(release string) (major, minor int) {
	if m := releaseForm.FindStringSubmatch(release); m != nil {
		major, _ = strconv.Atoi(m[1])
		minor, _ = strconv.Atoi(m[2])
	}
	return major, minor
}

// runs reports whether the pinned release runs on data that release wrote: on that of its own minor release, whichever
// patch, and on that of the one before.
func runs(release string) bool {
	major, minor := minorOf(release)
	pinnedMajor, pinnedMinor := minorOf(releaseOf(Image))
	return major == pinnedMajor && (minor == pinnedMinor || minor == pinnedMinor-1)
}

// file is an entry of the archive that fills the volume, a directory when its name ends in a slash.
type file struct {
	name, text string
	mode       int64
	owner      int
}

// configFiles are the files of the server of r that only root may change. relays is the file with Tailscale's relays;
// without it the one on the volume stays.
func configFiles(r *row, relays string) ([]file, error) {
	own := make([]region, len(r.Relays))
	for i, relay := range r.Relays {
		own[i] = ownRegion(relay)
	}
	ownText, err := relayFile(own)
	if err != nil {
		return nil, fmt.Errorf("headscale: encode the relays: %w", err)
	}
	mark, err := json.Marshal(marker{Domain: r.Domain, BaseDomain: r.BaseDomain, Version: releaseOf(r.Image),
		Relays: wire.RelaysInput{Tailscale: !r.RelaysFrom.IsZero(), Relays: append([]wire.Relay{}, r.Relays...)}})
	if err != nil {
		return nil, fmt.Errorf("headscale: encode the marker: %w", err)
	}
	files := []file{
		{name: configDir, mode: 0o755},
		{name: configFile, text: strings.NewReplacer("<domain>", r.Domain, "<base domain>", r.BaseDomain).Replace(configText), mode: configMode},
		{name: ownRelaysFile, text: ownText, mode: configMode},
		{name: markerFile, text: string(mark) + "\n", mode: configMode},
	}
	if relays != "" {
		files = append(files, file{name: relaysFile, text: relays, mode: configMode})
	}
	return files, nil
}

// strayed reports whether the volume v has another configuration than the server of r is to run with. A restored backup
// brings its own, and a restart of the server writes the right one.
func strayed(v *dockerapi.Volume, r *row) (bool, error) {
	files, err := configFiles(r, "")
	if err != nil {
		return false, err
	}
	for _, f := range files {
		if strings.HasSuffix(f.name, "/") {
			continue
		}
		if text, err := kept(v, f.name, maxRelayFile); err != nil || string(text) != f.text {
			return true, nil
		}
	}
	// The list changes by itself, but not whether there is one.
	public, err := kept(v, relaysFile, maxRelayFile)
	return err != nil || (string(public) == noRelays) != r.RelaysFrom.IsZero(), nil
}

// archive packs files as the Engine unpacks them, written at now.
func archive(files []file, now time.Time) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, f := range files {
		err := w.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Uid: f.owner, Gid: f.owner, Size: int64(len(f.text)), ModTime: now})
		if err == nil {
			_, err = w.Write([]byte(f.text))
		}
		if err != nil {
			return nil, fmt.Errorf("headscale: pack %s: %w", f.name, err)
		}
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("headscale: pack the configuration: %w", err)
	}
	return &buf, nil
}

// The first address of the network is its gateway and the second the server. Docker takes the addresses of the others
// that join it from the upper half, so that none gets the server's while its container is down.
func gatewayIn(subnet netip.Prefix) netip.Addr { return subnet.Masked().Addr().Next() }
func addressIn(subnet netip.Prefix) netip.Addr { return gatewayIn(subnet).Next() }
func othersIn(subnet netip.Prefix) netip.Prefix {
	a := subnet.Masked().Addr().As4()
	n := binary.BigEndian.Uint32(a[:]) + 1<<(32-subnet.Bits()-1)
	binary.BigEndian.PutUint32(a[:], n)
	return netip.PrefixFrom(netip.AddrFrom4(a), subnet.Bits()+1)
}

func labels() map[string]string { return map[string]string{core.LabelModule: ID} }

// networkOf is the server's network.
func networkOf(subnet netip.Prefix) dockerapi.NetworkCreate {
	return dockerapi.NetworkCreate{Name: networkName, Driver: "bridge", Labels: labels(),
		IPAM: &dockerapi.IPAM{Config: []dockerapi.IPAMConfig{{Subnet: subnet, IPRange: othersIn(subnet), Gateway: gatewayIn(subnet)}}}}
}

// containerOf is the container of the server of r. It publishes no port: what may reach the server does so at its
// address in the network, which no other program of the host can take while the container is down. Its log is bounded,
// because a stranger can make the server write a line with each request.
func containerOf(r *row) dockerapi.ContainerCreate {
	user := strconv.Itoa(serverUser)
	return dockerapi.ContainerCreate{
		Name: containerName,
		ContainerConfig: dockerapi.ContainerConfig{
			Image: r.Image, Cmd: []string{"serve"}, User: user + ":" + user, Labels: labels(),
			Env: []string{"HEADSCALE_CONFIG=" + path.Join(volumePath, configFile)},
		},
		HostConfig: &dockerapi.HostConfig{
			NetworkMode: networkName, ReadonlyRootfs: true, CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges"},
			RestartPolicy: dockerapi.RestartPolicy{Name: "unless-stopped"},
			Mounts:        []dockerapi.Mount{{Type: "volume", Source: volumeName, Target: volumePath}, {Type: "tmpfs", Target: "/tmp"}},
			LogConfig:     &dockerapi.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
		},
		NetworkingConfig: &dockerapi.NetworkingConfig{EndpointsConfig: map[string]*dockerapi.EndpointSettings{
			networkName: {IPAMConfig: &dockerapi.EndpointIPAMConfig{IPv4Address: r.Address}},
		}},
	}
}

// serverURL is where devices sign in at a server.
func serverURL(domain string) string { return "https://" + domain }

// runOf is what a deployment answers.
func runOf(r *row) wire.Run {
	return wire.Run{URL: serverURL(r.Domain), Address: r.Address.String(), Network: networkName, Container: containerName}
}
