package docker

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const takesFull = `{"name":"shop","networks":{"default":{"name":"shop_default"}},"volumes":{"files":{"name":"shop_files"}},
"secrets":{"key":{"name":"shop_key","file":"/srv/shop/key"}},"services":{"web":{"image":"nginx:1.27","networks":{"default":null},
"ports":[{"mode":"ingress","target":80,"published":"8080","protocol":"tcp"},{"target":90,"host_ip":"127.0.0.1","published":"9000-9010","protocol":"tcp"},{"target":53,"protocol":"udp"}],
"volumes":[{"type":"bind","source":"/srv/shop/data","target":"/data"},{"type":"volume","source":"files","target":"/files/"},{"type":"volume","target":"/cache"}],
"secrets":[{"source":"key"}],"tmpfs":["/run:size=1m"],"mem_limit":"67108864","deploy":{"resources":{"limits":{"cpus":0.333,"memory":"67108864"}}},"pids_limit":50}}}`

func takesContainer(c *dockerapi.ContainerJSON) {
	pids := int64(50)
	dkRunning(c)
	dkPorts("8080:80/tcp", "127.0.0.1:9000-9010:90/tcp", "0:53/udp")(c)
	c.HostConfig.Memory, c.HostConfig.NanoCpus, c.HostConfig.PidsLimit = 64<<20, 333000000, &pids
	c.Mounts = []dockerapi.MountPoint{
		{Type: "bind", Source: "/srv/shop/data", Destination: "/data"},
		{Type: "volume", Name: "shop_files", Source: "/var/lib/docker/volumes/shop_files/_data", Destination: "/files"},
		{Type: "volume", Name: dkID("unnamed"), Destination: "/cache"},
		{Type: "volume", Name: dkID("of the image"), Destination: "/other"},
		{Type: "bind", Source: "/srv/shop/key", Destination: "/run/secrets/key"},
		{Type: "volume", Name: "shop_kept", Destination: "/of/the/image"},
	}
	c.Config.Volumes = map[string]struct{}{"/of/the/image": {}, "/other": {}}
	c.NetworkSettings.Networks = map[string]*dockerapi.EndpointSettings{"shop_default": {}}
}

func takesLines(t *testing.T, resolved string, c dockerapi.ContainerJSON) string {
	t.Helper()
	given, err := compose.GivenOf([]byte(resolved))
	if err != nil {
		t.Fatal(err)
	}
	cs := []dockerapi.ContainerJSON{c}
	networks, err := newDKHost(t).dk().lostNetworks(context.Background(), "web", given["web"], cs)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range append(takenLines("web", given["web"], cs), networks...) {
		out = append(out, l.Op+l.Text)
	}
	return strings.Join(out, "\n")
}

func TestTakenLines(t *testing.T) {
	c := dkContainer("shop-web-1", takesContainer)
	if got := takesLines(t, takesFull, c); got != "" {
		t.Errorf("a container that has what the files declare:\n%s", got)
	}

	c.NetworkSettings.Networks["elsewhere"] = &dockerapi.EndpointSettings{}
	want := `-service web loses what the project's files do not declare: published port of Docker's choice (53/udp), published port 8080 (80/tcp), ` +
		`published port 9000-9010 on 127.0.0.1 (90/tcp), mount of /srv/shop/data at /data, mount of shop_files at /files, the unnamed volume at /cache with its data, mount of /srv/shop/key at /run/secrets/key, ` +
		`memory limit of 64 MiB, CPU limit of 0.333, process limit of 50
-service web loses network elsewhere, which the project's files do not declare; add it to them to keep it
-service web loses network shop_default, which the project's files do not declare; add it to them to keep it`
	if got := takesLines(t, `{"services":{"web":{"image":"nginx:1.27"}}}`, c); got != want {
		t.Errorf("a container of files that declare nothing:\n%s\nwant\n%s", got, want)
	}

	delete(c.NetworkSettings.Networks, "elsewhere")
	other := strings.NewReplacer("/srv/shop/data", "/opt/shop/data", `"published":"8080"`, `"host_ip":"127.0.0.1","published":"8080"`,
		"67108864", "33554432", `"name":"shop_files"`, `"name":"opt_files"`).Replace(takesFull)
	want = `-service web loses what the project's files do not declare: published port 8080 (80/tcp)
-service web gets others: /data is mounted from /opt/shop/data, not from /srv/shop/data; /files is mounted from opt_files, not from shop_files; memory limit is 32 MiB, not 64 MiB`
	if got := takesLines(t, other, c); got != want {
		t.Errorf("a container of files with other values:\n%s\nwant\n%s", got, want)
	}
}

// Every up that takes something away from a service names it, and the container
// that Compose leaves.
func TestUpNamesWhatItTakesAway(t *testing.T) {
	h := newDKHost(t)
	p := cuProject(t, h)
	h.results[cuKey(composeArgs(p, p.Profiles, "config", "--hash", "*"))] = core.CmdResult{Stdout: []byte("web new\n")}
	label := func(service, hash string) func(*dockerapi.ContainerJSON) {
		return dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: service, configHashLabel: hash})
	}
	h.docker.put(dkContainer("shop-web-1", takesContainer, label("web", "old")))
	h.docker.put(dkContainer("shop-debug-1", dkRunning, label("debug", "x")))
	plan, err := cuPlan(t, h, h.dk().composeUp(), cuInput)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []core.DiffLine{
		{Op: "-", Text: "service web loses what the project's files do not declare: published port of Docker's choice (53/udp), published port 9000-9010 on 127.0.0.1 (90/tcp), " +
			"mount of /srv/shop/data at /data, mount of shop_files at /files, the unnamed volume at /cache with its data, mount of /srv/shop/key at /run/secrets/key, memory limit of 64 MiB, CPU limit of 0.333, process limit of 50"},
		{Op: " ", Text: "container shop-debug-1 stays as it is: the project's files declare no service debug with its profiles"},
		{Op: " ", Text: "containers are created or recreated; a recreated container loses its writable layer and the networks it was connected to by hand"},
	} {
		if !slices.Contains(plan.Diff, want) {
			t.Errorf("the plan lacks %q:\n%+v", want.Text, plan.Diff)
		}
	}
}

// An update makes a container anew only when its image changed.
func TestUpdateNamesANetworkItMayTakeAway(t *testing.T) {
	w := newUpWorld(t)
	w.h.docker.putNetwork(dkNetwork("extra"))
	w.add("web", 1, dkRunning, dkOnNetwork(dkID("network:extra")))
	const want = "when its container is made anew, service web loses network extra, which the project's files do not declare; add it to them to keep it"
	if out, err := w.plan(w.h.dk().composeUpdate()); err != nil || !cuHasLine(out.Diff, "-", want) {
		t.Errorf("the plan says %v (%v), want %q", out.Diff, err, want)
	}
}
