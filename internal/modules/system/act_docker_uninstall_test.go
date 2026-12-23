package system

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/platform"
)

func TestDockerUninstallRefusals(t *testing.T) {
	cases := []struct {
		name  string
		input string
		setup func(h *sysHost)
		code  errcode.Code
		text  string
	}{
		{"integration on", `{"purge":false}`, func(h *sysHost) { h.firewallDockerIntegration(true) }, "system.firewall_integration_on", "firewall.docker.disable"},
		{"firewall change pending", `{"purge":false}`, func(h *sysHost) { h.pendingChange("c-fw", "firewall.rules.apply", core.StatePending) }, "system.firewall_pending", "c-fw"},
		{"firewall change to repair", `{"purge":false}`, func(h *sysHost) { h.pendingChange("c-fw", "firewall.docker.disable", core.StateNeedsRepair) }, "system.firewall_pending", "c-fw"},
		{"stack being deployed", `{"purge":false}`, func(h *sysHost) { h.pendingChange("c-st", "stacks.stack.deploy", core.StateApplying) }, "system.change_pending", "c-st (stacks.stack.deploy, applying)"},
		{"update being undone", `{"purge":false}`, func(h *sysHost) { h.pendingChange("c-up", "docker.compose.update", core.StateUndoing) }, "system.change_pending", "c-up"},
		{"update to repair", `{"purge":false}`, func(h *sysHost) { h.pendingChange("c-up", "docker.compose.update", core.StateNeedsRepair) }, "system.change_pending", "c-up"},
		{"backup run", `{"purge":false}`, func(h *sysHost) { h.hold("compose:shop", "backup-run:nightly") }, "system.change_pending", "backup run nightly"},
		{"labelled containers", `{"purge":false}`, func(h *sysHost) {
			h.dockerDaemon(true)
			h.dockerCounts(2, 1, 1, map[string]string{"npm-1": "npm", "derp-1": "derp"})
		}, "system.docker_labelled", "npm-1"},
		{"purge with daemon down", `{"purge":true}`, func(h *sysHost) { h.dockerDaemon(false) }, "system.purge_refused", "daemon"},
		{"purge onto a mount point", `{"purge":true}`, func(h *sysHost) {
			h.dockerDaemon(true)
			h.dockerCounts(0, 0, 0, nil)
			h.purge.checkErr = platform.ErrPurgeMount
		}, "system.purge_refused", "mount"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newSysHost(t)
			h.installed("docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin")
			c.setup(h)
			_, err := h.planErr("system.docker.uninstall", c.input)
			if errcode.From(err).Code != c.code || !strings.Contains(err.Error(), c.text) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestDockerUninstallKeepsOrPurgesData(t *testing.T) {
	h := newSysHost(t)
	h.installed("docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin")
	h.dockerDaemon(false)
	h.run(planVec("remove", sortedDockerPackages), "Remv docker-compose-plugin [2]\nRemv docker-buildx-plugin [0.17]\nRemv docker-ce [5:27.3]\nRemv docker-ce-cli [5:27.3]\nRemv containerd.io [1.7]\n0 upgraded, 0 newly installed, 5 to remove and 0 not upgraded.\n", 0)
	h.run(resimVec("remove", sortedDockerPackages), "Remv docker-compose-plugin [2]\nRemv docker-buildx-plugin [0.17]\nRemv docker-ce [5:27.3]\nRemv docker-ce-cli [5:27.3]\nRemv containerd.io [1.7]\n0 upgraded, 0 newly installed, 5 to remove and 0 not upgraded.\n", 0)
	h.run(runVec("remove", sortedDockerPackages), "", 0)
	plan := h.plan(t, "system.docker.uninstall", `{"purge":false}`)
	if !strings.Contains(plan.Text(), "labelled-container check could not run") || plan.Phrase != h.hostName() {
		t.Fatalf("plan:\n%s phrase=%q", plan.Text(), plan.Phrase)
	}
	if _, err := h.applyTask("system.docker.uninstall", `{"purge":false}`); err != nil {
		t.Fatal(err)
	}
	if len(h.purge.purged) != 0 || !slices.Contains(h.calls(), runVec("remove", sortedDockerPackages)) {
		t.Fatalf("purged=%v calls=%v", h.purge.purged, h.calls())
	}

	h2 := newSysHost(t)
	h2.installed("docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin")
	h2.dockerDaemon(true)
	h2.dockerCounts(3, 5, 2, nil)
	h2.file("/etc/docker/daemon.json", []byte(`{"data-root":"/srv/docker"}`))
	for _, v := range []string{planVec("remove", sortedDockerPackages), resimVec("remove", sortedDockerPackages)} {
		h2.run(v, "Remv docker-ce [5:27.3]\nRemv docker-ce-cli [5:27.3]\nRemv containerd.io [1.7]\nRemv docker-buildx-plugin [0.17]\nRemv docker-compose-plugin [2]\n0 upgraded, 0 newly installed, 5 to remove and 0 not upgraded.\n", 0)
	}
	h2.run(runVec("remove", sortedDockerPackages), "", 0)
	plan = h2.plan(t, "system.docker.uninstall", `{"purge":true}`)
	if plan.Phrase != "purge docker on "+h2.hostName() || !strings.Contains(plan.Text(), "3 containers, 5 images, 2 volumes") || !strings.Contains(plan.Text(), "data-root /srv/docker: its 3 containers, 5 images, 2 volumes are left alone") || strings.Contains(plan.Text(), "volumes: /var/lib/docker") {
		t.Fatalf("plan:\n%s phrase=%q", plan.Text(), plan.Phrase)
	}
	if _, err := h2.applyTask("system.docker.uninstall", `{"purge":true}`); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h2.purge.purged, []string{"/var/lib/docker", "/var/lib/containerd"}) {
		t.Fatalf("purged = %v", h2.purge.purged)
	}
}

const removeDockerSim = "Remv containerd.io [1.7]\nRemv docker-buildx-plugin [0.17]\nRemv docker-ce [5:27.3]\nRemv docker-ce-cli [5:27.3]\nRemv docker-compose-plugin [2]\n0 upgraded, 0 newly installed, 5 to remove and 0 not upgraded.\n"

// dockerUninstallHost has the five packages installed, the daemon running with nothing in it, and the
// removal registered for plan, re-simulation and run.
func dockerUninstallHost(t *testing.T) *sysHost {
	h := newSysHost(t)
	h.installed(dockerPackages...)
	h.dockerDaemon(true)
	h.dockerCounts(0, 0, 0, nil)
	h.run(planVec("remove", sortedDockerPackages), removeDockerSim, 0)
	h.run(resimVec("remove", sortedDockerPackages), removeDockerSim, 0)
	h.runChanges(runVec("remove", sortedDockerPackages), "", 0, "bash")
	return h
}

func TestDockerUninstallRemovesOnlyOwnedRepoFiles(t *testing.T) {
	h := dockerUninstallHost(t)
	// The list file is Darkpanel's; the keyring was there before and stays.
	if err := (shFiles{h: h}).WriteFile(context.Background(), ID, dockerListPath, []byte("deb x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.file(dockerKeyringPath, []byte("key"))
	plan := h.plan(t, "system.docker.uninstall", `{"purge":false}`)
	if !strings.Contains(plan.Text(), dockerListPath) || strings.Contains(plan.Text(), dockerKeyringPath) {
		t.Fatalf("plan:\n%s", plan.Text())
	}
	out, err := h.applyTask("system.docker.uninstall", `{"purge":false}`)
	if err != nil {
		t.Fatal(err)
	}
	if h.exists(dockerListPath) || !h.exists(dockerKeyringPath) {
		t.Fatalf("list present %v, keyring present %v", h.exists(dockerListPath), h.exists(dockerKeyringPath))
	}
	for _, want := range []string{`"removed":["containerd.io","docker-buildx-plugin","docker-ce","docker-ce-cli","docker-compose-plugin"]`, `"files":["` + dockerListPath + `"]`, `"purged":[]`} {
		if !strings.Contains(out, want) {
			t.Errorf("output %s lacks %s", out, want)
		}
	}
}

func TestDockerUninstallStillRefusesOtherProtectedRemovals(t *testing.T) {
	h := dockerUninstallHost(t)
	h.run(planVec("remove", sortedDockerPackages), "Remv openssh-server [1:9.6]\n"+strings.Replace(removeDockerSim, "5 to remove", "6 to remove", 1), 0)
	_, err := h.planErr("system.docker.uninstall", `{"purge":false}`)
	if errcode.From(err).Code != errcode.SystemProtectedPackage || !strings.Contains(err.Error(), "openssh-server") || strings.Contains(err.Error(), "docker-ce") {
		t.Fatalf("err = %v", err)
	}
}

func TestDockerUninstallTaskRechecksTheRefusals(t *testing.T) {
	h := dockerUninstallHost(t)
	h.plan(t, "system.docker.uninstall", `{"purge":false}`)
	h.pendingChange("c1", "system.docker.uninstall", "applying") // the uninstall's own change: applyTask names it c1
	h.pendingChange("c-st", "stacks.stack.deploy", "applying")
	_, err := h.applyTask("system.docker.uninstall", `{"purge":false}`)
	if d := errcode.From(err); d.Code != errcode.SystemChangePending || !strings.Contains(d.Detail, "c-st") || strings.Contains(d.Detail, "c1 ") ||
		slices.Contains(h.calls(), runVec("remove", sortedDockerPackages)) {
		t.Fatalf("err = %v calls=%v", err, h.calls())
	}
}

func TestDockerUninstallNamesEveryLabelledContainer(t *testing.T) {
	h := dockerUninstallHost(t)
	h.dockerCounts(2, 1, 1, map[string]string{"npm-1": "npm", "derp-1": "derp"})
	_, err := h.planErr("system.docker.uninstall", `{"purge":false}`)
	for _, want := range []string{"npm-1 (npm)", "derp-1 (derp)"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %s", err, want)
		}
	}
}

// Compose labels the containers of a Git stack from the stack's own files, so
// their label names no module and that of a trusted stack may be missing. The
// folder of their project tells whose they are.
func TestDockerUninstallSeesStacks(t *testing.T) {
	const tree = "/var/lib/darkpanel-data/stacks/shop/repo"
	of := func(dir string, more map[string]string) map[string]string {
		labels := map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.project.working_dir": dir}
		maps.Copy(labels, more)
		return labels
	}
	h := dockerUninstallHost(t)
	h.run("/usr/bin/apt-cache policy -- docker-ce", "docker-ce:\n  Installed: 1.0-1\n  Candidate: 1.0-1\n", 0)
	h.docker.labels = map[string]map[string]string{
		"untrusted": of(tree+"/deploy", map[string]string{core.LabelModule: ""}), "trusted": of(tree, nil), "own": of("/srv/shop", nil), "none": nil,
	}
	for _, input := range []string{`{"purge":false}`, `{"purge":true}`} {
		_, err := h.planErr("system.docker.uninstall", input)
		if e := errcode.From(err); e.Code != errcode.SystemDockerLabelled || !strings.HasSuffix(e.Detail, ": trusted (stack shop), untrusted (stack shop)") {
			t.Errorf("%s: err = %v, want a refusal that names both containers and their stack", input, err)
		}
	}
	if got := h.readResource(t, "docker"); !strings.Contains(got,
		`"labelled":[{"name":"trusted","module":"stacks","stack":"shop"},{"name":"untrusted","module":"stacks","stack":"shop"}]`) {
		t.Errorf("the resource answers %s, want the containers of the stack", got)
	}
	delete(h.docker.labels, "untrusted")
	delete(h.docker.labels, "trusted")
	h.plan(t, "system.docker.uninstall", `{"purge":true}`)
}

func TestDockerUninstallIntegrationOnWithTheFirewallDisabled(t *testing.T) {
	h := dockerUninstallHost(t)
	h.firewallDockerIntegration(true)
	h.firewallEnabled(false)
	_, err := h.planErr("system.docker.uninstall", `{"purge":false}`)
	if errcode.From(err).Code != errcode.SystemFirewallIntegrationOn || !strings.Contains(err.Error(), "enable the firewall module") {
		t.Fatalf("err = %v", err)
	}
}

func TestFirewallDockerFlag(t *testing.T) {
	h := newSysHost(t)
	ctx := context.Background()
	if _, err := firewallDockerFlag(ctx, h.env()); err == nil {
		t.Fatal("no error without the firewall's table")
	}
	h.exec(`CREATE TABLE firewall_settings (id INTEGER PRIMARY KEY CHECK (id = 1), docker INTEGER NOT NULL DEFAULT 0, settings TEXT NOT NULL) STRICT`)
	if on, err := firewallDockerFlag(ctx, h.env()); err != nil || on {
		t.Fatalf("no row: on=%v err=%v", on, err)
	}
	h.exec(`INSERT INTO firewall_settings (id, docker, settings) VALUES (1, 1, '{}')`)
	if on, err := firewallDockerFlag(ctx, h.env()); err != nil || !on {
		t.Fatalf("row: on=%v err=%v", on, err)
	}
}

func TestUninstallAndEngineUpdateActOnTheInstalledDockerPackages(t *testing.T) {
	partial := []string{"containerd.io", "docker-ce", "docker-ce-cli"}
	h := newSysHost(t)
	h.installed(partial...)
	h.dockerDaemon(false)
	sim := "Remv docker-ce [5:27.3]\nRemv docker-ce-cli [5:27.3]\nRemv containerd.io [1.7]\n0 upgraded, 0 newly installed, 3 to remove and 0 not upgraded.\n"
	h.run(planVec("remove", partial), sim, 0)
	if _, err := h.planErr("system.docker.uninstall", `{"purge":false}`); err != nil {
		t.Fatalf("uninstall of a docker-ce without its plugins: %v", err)
	}
	h.run(planVec("install-only-upgrade", []string{"docker-ce", "docker-ce-cli", "containerd.io"}), "Inst docker-ce [5:27.0] (5:27.3 Docker:noble [amd64])\n1 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.\n", 0)
	if _, err := h.planErr("system.docker.engine-update", `{}`); err != nil {
		t.Fatalf("engine-update of a docker-ce without its plugins: %v", err)
	}
	none := newSysHost(t)
	if _, err := none.planErr("system.docker.engine-update", `{}`); errcode.From(err).Code != errcode.SystemNameInvalid {
		t.Fatalf("engine-update without docker-ce: err = %v", err)
	}
}

func TestDockerUninstallPurgeRefusalsTheFakeCanReach(t *testing.T) {
	h := dockerUninstallHost(t)
	h.file("/etc/docker/daemon.json", []byte(`{not json`))
	if _, err := h.planErr("system.docker.uninstall", `{"purge":true}`); errcode.From(err).Code != errcode.SystemPurgeRefused || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("invalid daemon.json: err = %v", err)
	}
	h2 := dockerUninstallHost(t)
	h2.purge.purgeErr = platform.ErrPurgeMount
	_, err := h2.applyTask("system.docker.uninstall", `{"purge":true}`)
	if errcode.From(err).Code != errcode.SystemPurgeRefused || !strings.Contains(err.Error(), "Docker was removed, but /var/lib/docker was not deleted") {
		t.Fatalf("purge failing after the removal: err = %v", err)
	}
	if !slices.Contains(h2.calls(), runVec("remove", sortedDockerPackages)) {
		t.Fatal("the packages were not removed before the purge")
	}
}

const signInFile = engine.DockerConfigDir + "/config.json"

// signIn signs the host in to registries. Each has replaced a sign-in before it, whose password its change keeps
// sealed for an undo.
func (h *sysHost) signIn(t *testing.T, registries ...string) {
	t.Helper()
	for _, registry := range registries {
		if err := h.mod().signIns(h.env()).Put(context.Background(), registryauth.Login{Registry: registry, Username: "acme-bot", Password: "s3cret", Tag: "t",
			State: registryauth.Accepted}); err != nil {
			t.Fatal(err)
		}
		id, key := "login-"+registry, registryauth.LockPrefix+registry
		h.change(id, "docker.registry.login", core.StateCompleted, "")
		h.exec(`INSERT INTO core_lock_epochs (key, epoch) VALUES (?, 2)`, key)
		h.exec(`UPDATE core_changes SET lock_epochs = json_object(?, 2) WHERE id = ?`, key, id)
		h.exec(`INSERT INTO core_effects (change_id, seq, kind, resource, local, inverse_local, before_json, state, secret_ct, created_at, updated_at)
			VALUES (?, 1, 'modify', ?, 1, 1, '{"state":null}', ?, x'01', '', '')`, id, key, core.EffectMade)
	}
	h.file(signInFile, []byte(`{"auths":{"`+strings.Join(registries, `":{"auth":"YWNtZS1ib3Q6czNjcmV0"},"`)+`":{"auth":"YWNtZS1ib3Q6czNjcmV0"}}}`))
}

// holdsSignIns checks that the host holds n sign-ins and no password but theirs and, once the change engine has made
// its next purge, those that they replaced.
func (h *sysHost) holdsSignIns(t *testing.T, n int) {
	t.Helper()
	ctx := context.Background()
	left, err := h.mod().signIns(h.env()).List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := core.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{},
		Redact: schema.Redact, Base: h.env()})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if err := eng.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	var former int
	if err := h.db.Read().QueryRow(`SELECT count(*) FROM core_effects WHERE secret_ct IS NOT NULL`).Scan(&former); err != nil {
		t.Fatal(err)
	}
	if len(left) != n || h.exists(signInFile) != (n > 0) || former != n {
		t.Errorf("%d sign-ins, the file: %t, and %d replaced passwords; want %d of each", len(left), h.exists(signInFile), former, n)
	}
}

// TestRegistryDockerUninstall: the host's sign-ins to registries go with Docker. The plan names the registries and
// not whose sign-ins they are, since an operator reads it.
func TestRegistryDockerUninstall(t *testing.T) {
	signedIn := func(t *testing.T, registries ...string) *sysHost {
		t.Helper()
		h := dockerUninstallHost(t)
		h.signIn(t, registries...)
		return h
	}

	t.Run("plan", func(t *testing.T) {
		hashes := map[string]bool{}
		for want, registries := range map[string][]string{
			"": nil,
			"- the sign-in to ghcr.io, with its password\n":                                    {"ghcr.io"},
			"- the sign-ins to Docker Hub and ghcr.io, with their passwords\n":                 {"ghcr.io", "docker.io"},
			"- the sign-ins to Docker Hub, ghcr.io and r.example:5000, with their passwords\n": {"r.example:5000", "ghcr.io", "docker.io"},
		} {
			plan := signedIn(t, registries...).plan(t, "system.docker.uninstall", `{"purge":false}`)
			if text := plan.Text(); !strings.Contains(text, want) || strings.Contains(text, "sign-in") != (want != "") || strings.Contains(text, "acme") {
				t.Errorf("the plan says\n%s\nwant %q and no user", text, want)
			}
			hashes[plan.StateHash] = true
		}
		if len(hashes) != 4 {
			t.Errorf("four sets of sign-ins have %d state hashes", len(hashes))
		}
	})

	for _, input := range []string{`{"purge":false}`, `{"purge":true}`} {
		t.Run("task "+input, func(t *testing.T) {
			h := signedIn(t, "ghcr.io", "docker.io")
			if _, err := h.applyTask("system.docker.uninstall", input); err != nil {
				t.Fatal(err)
			}
			h.holdsSignIns(t, 0)
		})
	}

	t.Run("packages that stay", func(t *testing.T) {
		h := signedIn(t, "ghcr.io", "docker.io")
		h.run(runVec("remove", sortedDockerPackages), "E: Sub-process /usr/bin/dpkg returned an error code (1)", 100)
		if _, err := h.applyTask("system.docker.uninstall", `{"purge":false}`); err == nil {
			t.Fatal("the task succeeded")
		}
		h.holdsSignIns(t, 0)
	})

	t.Run("refused", func(t *testing.T) {
		h := signedIn(t, "ghcr.io", "docker.io")
		h.pendingChange("c-fw", "firewall.docker.enable", "applying")
		if _, err := h.applyTask("system.docker.uninstall", `{"purge":false}`); errcode.From(err).Code != errcode.SystemFirewallPending {
			t.Fatalf("err = %v", err)
		}
		h.holdsSignIns(t, 2)
	})

	// The passwords stay in the file, so Docker stays as well.
	t.Run("a file that stays", func(t *testing.T) {
		h := signedIn(t, "ghcr.io", "docker.io")
		h.signIns = errors.New("read-only file system")
		if _, err := h.applyTask("system.docker.uninstall", `{"purge":false}`); errcode.From(err).Code != errcode.DockerComposeUnavailable ||
			slices.Contains(h.calls(), runVec("remove", sortedDockerPackages)) {
			t.Fatalf("err = %v calls=%v", err, h.calls())
		}
		h.holdsSignIns(t, 2)
	})

	// Docker takes sign-ins until it stops, which apt does some seconds into its run.
	t.Run("a sign-in meanwhile", func(t *testing.T) {
		h := signedIn(t, "ghcr.io")
		h.during = map[string]func(){runVec("remove", sortedDockerPackages): func() { h.signIn(t, "quay.io") }}
		out, err := h.applyTask("system.docker.uninstall", `{"purge":false}`)
		if err != nil {
			t.Fatal(err)
		}
		h.holdsSignIns(t, 0)
		a, err := h.action("system.docker.uninstall")
		if err != nil {
			t.Fatal(err)
		}
		verify := func() error {
			return a.Handler.Verify(context.Background(), h.env(), json.RawMessage(`{"purge":false}`), json.RawMessage(out))
		}
		if err := verify(); err != nil {
			t.Errorf("Verify = %v", err)
		}
		h.signIn(t, "r.example")
		if err := verify(); errcode.From(err).Code != errcode.PlanStateChanged || !strings.Contains(err.Error(), "r.example") || strings.Contains(err.Error(), "acme") {
			t.Errorf("Verify with a sign-in that came later = %v, want %s that names its registry", err, errcode.PlanStateChanged)
		}
	})
}

// TestRegistryDockerInstallUndo: the sign-ins go as well when the install of Docker is undone, by hand or because nobody
// kept it.
func TestRegistryDockerInstallUndo(t *testing.T) {
	// installed is a host whose Docker system.docker.engine-install brought.
	installed := func(t *testing.T) *sysHost {
		t.Helper()
		h := newSysHost(t)
		h.run(aptGet+" "+strings.Join(platform.SystemAptUpdate(dockerListPath), " "), "Hit:1 https://download.docker.com/linux/ubuntu noble InRelease\n", 0)
		h.run(resimVec("install", dockerPackages), "Inst docker-ce (5:27.3 Docker:noble [amd64])\n0 upgraded, 1 newly installed, 0 to remove and 0 not upgraded.\n", 0)
		h.runChanges(runVec("install", dockerPackages), "", 0, append([]string{"bash"}, dockerPackages...)...)
		if _, err := h.applyTask("system.docker.engine-install", `{}`); err != nil {
			t.Fatal(err)
		}
		h.run(planVec("remove", sortedDockerPackages), removeDockerSim, 0)
		h.runChanges(runVec("remove", sortedDockerPackages), "", 0, "bash")
		h.signIn(t, "ghcr.io", "docker.io")
		return h
	}
	removed := func(h *sysHost) bool { return slices.Contains(h.calls(), runVec("remove", sortedDockerPackages)) }

	t.Run("undone", func(t *testing.T) {
		h := installed(t)
		h.during = map[string]func(){runVec("remove", sortedDockerPackages): func() {
			if left, err := h.mod().signIns(h.env()).List(context.Background()); err != nil || len(left) != 0 {
				t.Errorf("%d sign-ins (%v) while the packages go, want none that a failure could leave behind", len(left), err)
			}
			h.signIn(t, "quay.io")
		}}
		if err := h.undo("system.docker.engine-install"); err != nil || !removed(h) {
			t.Fatalf("undo = %v, packages removed: %t", err, removed(h))
		}
		h.holdsSignIns(t, 0)
	})

	for name, c := range map[string]struct {
		packages []string
		left     int
	}{
		"packages already gone":         {[]string{"bash"}, 0},
		"another Docker in their place": {[]string{"bash", "docker.io"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			h := installed(t)
			h.installed(c.packages...)
			if err := h.undo("system.docker.engine-install"); err != nil || removed(h) {
				t.Fatalf("undo = %v, packages removed: %t", err, removed(h))
			}
			h.holdsSignIns(t, c.left)
		})
	}

	t.Run("refused", func(t *testing.T) {
		h := installed(t)
		h.run(planVec("remove", sortedDockerPackages), "Remv openssh-server [1:9.6]\n"+strings.Replace(removeDockerSim, "5 to remove", "6 to remove", 1), 0)
		if err := h.undo("system.docker.engine-install"); errcode.From(err).Code != errcode.SystemRemovalRefused || removed(h) {
			t.Fatalf("undo = %v, packages removed: %t", err, removed(h))
		}
		h.holdsSignIns(t, 2)
	})

	t.Run("a file that stays", func(t *testing.T) {
		h := installed(t)
		h.signIns = errors.New("read-only file system")
		if err := h.undo("system.docker.engine-install"); errcode.From(err).Code != errcode.DockerComposeUnavailable || !core.IsDefinite(err) || removed(h) {
			t.Fatalf("undo = %v, packages removed: %t; want a definite refusal", err, removed(h))
		}
		h.holdsSignIns(t, 2)
	})
}
