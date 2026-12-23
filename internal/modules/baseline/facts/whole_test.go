package facts

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/users"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// wholeHost is a host of which every part can be read. The word s3cret stands
// wherever a real host keeps a secret that a reader comes across.
func wholeHost(t *testing.T) (*fakeHost, core.Env) {
	const secret = "s3cret"
	h, env := sshHost(t)
	asSshd(&env, sshdPrints, 22, nil)
	h.mounts += procMount
	h.root("/usr/lib/os-release", "ID=debian\nVERSION_ID=\"13\"\nVERSION_CODENAME=trixie\n")
	h.link("/etc/os-release", "../usr/lib/os-release")
	h.uptime = 3600
	h.root("/proc/sys/kernel/randomize_va_space", "2\n")
	h.file("/var/lib/ubuntu-advantage/private/machine-token.json", 0, 0, 0o600, secret)
	h.root("/etc/default/ssh", "SSHD_OPTS=\"-o SetEnv=TOKEN="+secret+"\"\n")
	for _, key := range []string{"/etc/ssh/ssh_host_ed25519_key", "/etc/ssh/ssh_host_rsa_key"} {
		h.file(key, 0, 0, 0o600, secret)
	}
	h.file("/etc/shadow", 0, 42, 0o640, "deploy:$y$j9T$"+secret+":20000:0:99999:7:::\n")
	h.keys["deploy"] = "command=\"/bin/x " + secret + "\" " + strings.TrimSpace(rsaPublic(t, 1024)) + " " + secret + "\n"
	h.file("/usr/bin/sudo", 0, 0, 0o4755, "")
	h.file("/etc/sudoers", 0, 0, 0o440, "Defaults passprompt=\""+secret+"\"\ndeploy ALL=(ALL) NOPASSWD: /bin/x "+secret+", ALL\ndeploy ALL=(ALL "+secret+"\n@includedir /etc/sudoers.d\n")
	h.dir("/etc/sudoers.d", 0, 0, 0o755)
	h.root("/etc/apt/sources.list.d/vendor.list", "deb [trusted=yes] https://user:"+secret+"@vendor.example/ stable main\n")
	env.Exec.(programs)["/usr/bin/apt-config dump"] = core.CmdResult{Stdout: []byte("Acquire::http::Proxy \"http://user:" + secret + "@proxy/\";\n")}
	env.Exec.(programs)["/usr/bin/dpkg-query "+strings.Join(platform.SystemDpkgQuery(), " ")] = core.CmdResult{Stdout: []byte("telnetd\t0.17\tamd64\tinstall ok installed\tno\toptional\tx\n")}
	h.root("/etc/systemd/system/app.service", "[Service]\nEnvironment=TOKEN="+secret+"\nExecStart=/usr/bin/python3 /opt/app/run.py --token "+secret+" /etc/"+secret+"\n")
	h.root("/usr/bin/python3", "")
	h.root("/etc/"+secret, "")
	h.file("/opt/app/run.py", 1000, 1000, 0o755, secret)
	h.link("/var/run", "/run")
	h.root("/run/docker.sock", "")
	h.engine = &fakeEngine{containers: map[string]dockerapi.ContainerJSON{"c1": {ID: "c1", Name: "/app",
		Config:     dockerapi.ContainerConfig{Image: "app", Env: []string{"TOKEN=" + secret}, Cmd: []string{secret}, Entrypoint: []string{secret}, Labels: map[string]string{"token": secret}},
		HostConfig: dockerapi.HostConfig{SecurityOpt: []string{`seccomp={"comment":"` + secret + `"}`}}}}}
	h.found, h.owners["/usr/bin/su"] = []string{"/usr/bin/su"}, "util-linux"
	return h, env
}

func wholeInput() Input {
	return Input{Packages: []string{"telnetd"}, Sysctls: []string{"kernel.randomize_va_space"}, Exposure: true}
}

// The hash of a password never leaves the module users: see TestAccountFacts
// there.
func TestFactsHoldNoSecret(t *testing.T) {
	h, env := wholeHost(t)
	f, err := newReader(h.deps()).Read(t.Context(), env, wholeInput())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "s3cret") {
		t.Errorf("the facts hold a secret: %s", raw)
	}
	if want := []Gap{{Part: PartSudo, Reason: "/etc/sudoers line 3 could not be followed", Partly: true}}; !slices.Equal(f.Failed, want) {
		t.Errorf("failed %+v, want %+v", f.Failed, want)
	}
	if f.SSH.Differs == "" || len(f.SSH.Passwords) == 0 || len(f.Keys.Keys) != 1 || len(f.Sudo) != 1 || len(f.Apt.Unsigned) != 1 || len(f.Packages) != 1 ||
		len(f.Listeners) == 0 || len(f.Docker.Containers) != 1 || len(f.Files) != 1 || len(f.Secrets) == 0 || len(f.Sysctls) != 1 || len(f.Setuid.Files) != 1 {
		t.Errorf("a part that holds a secret was not read: %s", raw)
	}
	for _, name := range h.opened {
		if strings.HasSuffix(name, "_key") || strings.HasSuffix(name, "shadow") || strings.HasSuffix(name, "token.json") {
			t.Errorf("%s was opened", name)
		}
	}
}

func TestCutLists(t *testing.T) {
	h := newHost(t)
	h.accounts = []users.AccountFact{{Name: "root"}, {Name: "toor"}, {Name: "daemon", UID: 1}}
	for i := range MaxAccounts - 2 {
		h.accounts = append(h.accounts, users.AccountFact{Name: fmt.Sprintf("user%d", i), UID: 1000 + i})
	}
	h.procs[7] = process{comm: "x"}
	for i := range MaxListeners + 1 {
		h.listen(netstat.ProtoTCP, fmt.Sprintf("0.0.0.0:%d", 1000+i), 0, 7)
	}
	for i := range MaxSetuid + 1 {
		h.found = append(h.found, fmt.Sprintf("/usr/bin/%d", i))
	}
	r := newReader(h.deps())
	maps.DeleteFunc(r.parts, func(part string, _ partFunc) bool {
		return !slices.Contains([]string{PartAccounts, PartListeners, PartSetuid}, part)
	})
	for _, part := range Parts() {
		if r.parts[part] == nil {
			r.parts[part] = parts(nil).parts[part]
		}
	}
	f, err := r.Read(t.Context(), testEnv(t), Input{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{PartAccounts, PartListeners, PartSetuid}; !slices.Equal(f.Cut, want) || len(f.Failed) != 0 {
		t.Errorf("cut %q, failed %+v, want %q", f.Cut, f.Failed, want)
	}
	if len(f.Accounts) != MaxAccounts || f.Accounts[1].Name != "toor" || len(f.Listeners) != MaxListeners || len(f.Setuid.Files) != MaxSetuid {
		t.Errorf("%d accounts, %s the second, %d listeners, %d files", len(f.Accounts), f.Accounts[1].Name, len(f.Listeners), len(f.Setuid.Files))
	}
	h.accounts, h.sockets, h.found = h.accounts[:MaxAccounts], h.sockets[:MaxListeners], h.found[:MaxSetuid]
	if f, err = r.Read(t.Context(), testEnv(t), Input{}); err != nil || len(f.Cut) != 0 {
		t.Errorf("cut %q, %v; want none of lists that just fit", f.Cut, err)
	}
}

// No path on a file system that may not answer is touched, whichever part
// comes to it, and each part says what it left alone.
func TestForeignMounts(t *testing.T) {
	h, env := wholeHost(t)
	foreign := map[string]string{"/home": "nfs4", "/srv": "cifs", "/opt/app": "fuse.sshfs", "/mnt": "autofs", "/etc/more": "fuse.rclone", "/var/tmp": "nfs",
		"/proc/uptime": "fuse.lxcfs"} // as in every LXC container
	id := 100
	for point, kind := range foreign {
		h.mounts += fmt.Sprintf("%d 30 0:%d / %s rw,relatime - %s source rw\n", id, id, point, kind)
		id++
	}
	h.root("/etc/sudoers", "@include /mnt/rules\n@include /etc/more/rules\ndeploy ALL=ALL\n")
	h.link("/usr/local/bin/tool", "/srv/tool")
	h.link("/etc/apt/sources.list.d/more.list", "/etc/more/sources")
	h.link("/etc/ssh/ssh_host_rsa_key", "/mnt/keys/rsa")
	for _, dir := range []string{"/usr", "/srv", "/var/tmp", "/home"} {
		h.dir(dir, 0, 0, 0o755)
	}
	h.touched = nil
	f, err := newReader(h.deps()).Read(t.Context(), env, wholeInput())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range h.touched {
		for point := range foreign {
			if below(point, name) {
				t.Errorf("%s was touched", name)
			}
		}
	}
	for part, points := range map[string][]string{
		PartSSH: {"/mnt (autofs)"}, PartSudo: {"/etc/more (fuse.rclone)", "/mnt (autofs)"}, PartApt: {"/etc/more (fuse.rclone)"},
		PartFiles: {"/opt/app (fuse.sshfs)", "/srv (cifs)"}, PartSecrets: {"/mnt (autofs)"}, PartSetuid: {"/etc/more (fuse.rclone)", "/home (nfs4)", "/opt/app (fuse.sshfs)", "/srv (cifs)", "/var/tmp (nfs)"},
	} {
		want := "files below " + strings.Join(points, ", ") + ", which may not answer"
		if g, _ := gap(f, part); !g.Partly || g.Reason != want {
			t.Errorf("%s: %+v, want the rest and %q", part, g, want)
		}
	}
	if g, partly := gap(f, PartOS); partly || f.OS == nil || f.OS.UptimeSeconds != 3600 {
		t.Errorf("os: %+v, %+v; want all of it", f.OS, g)
	}
	for point := range foreign {
		if dir, name := path.Split(point); !slices.Contains(h.walker.mounted[path.Clean(dir)], name) {
			t.Errorf("the search does not know that something is mounted on %s", point)
		}
	}
	if want := []Unread{{"deploy", "/home (nfs4) may not answer"}}; !slices.Equal(f.Keys.Unread, want) {
		t.Errorf("unread keys %+v, want %+v", f.Keys.Unread, want)
	}
	for _, folder := range h.searched {
		if _, away := foreign[folder.path]; away {
			t.Errorf("%s was searched", folder.path)
		}
	}
	if len(f.Sudo) != 1 || !slices.ContainsFunc(h.searched, func(o folder) bool { return o.path == "/usr" }) {
		t.Errorf("sudo %+v, searched %+v: what lies elsewhere was not read", f.Sudo, h.searched)
	}
}

// A line of the mount table that nobody knows takes nothing from a part but
// that it is whole.
func TestAnUnknownMount(t *testing.T) {
	h, env := wholeHost(t)
	h.mounts += "a line that no kernel prints\n"
	h.root("/etc/sudoers", "deploy ALL=ALL\n")
	f, err := newReader(h.deps()).Read(t.Context(), env, wholeInput())
	if err != nil {
		t.Fatal(err)
	}
	var want []Gap
	for _, part := range []string{PartOS, PartSSH, PartKeys, PartSudo, PartApt, PartDocker, PartFiles, PartSecrets, PartSysctls, PartSetuid} {
		want = append(want, Gap{Part: part, Reason: "line 3 of the mount table has an unknown form", Partly: true})
	}
	if !slices.Equal(f.Failed, want) {
		t.Errorf("failed %+v, want %+v", f.Failed, want)
	}
	if f.OS == nil || f.SSH == nil || f.Docker == nil || len(f.Files) == 0 || len(f.Sysctls) != 1 {
		t.Errorf("facts %+v, want everything that could be read", f)
	}
	h.mounts = "a line that no kernel prints\n"
	if f, err = newReader(h.deps()).Read(t.Context(), env, wholeInput()); err != nil {
		t.Fatal(err)
	}
	if g, _ := gap(f, PartOS); g.Partly || g.Reason != "the mount table has an unknown form" {
		t.Errorf("without a line that is known: %+v", g)
	}
}

func TestSetuid(t *testing.T) {
	h := newHost(t)
	h.mounts += "31 30 0:31 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw\n32 30 0:32 / /data rw - ext4 /dev/sdb1 rw\n33 32 0:33 / /data/home/nas rw - nfs4 nas:/ rw\n" +
		"34 30 0:34 / /srv rw,nosuid - nfs4 nas:/ rw\n35 30 0:35 / /opt/disk rw - xfs /dev/sdc1 rw\n36 30 0:36 / /opt/cloud rw,nosuid,nodev - fuse.rclone cloud: rw\n" +
		"37 30 0:37 / /opt/jail/proc rw - proc proc rw\n38 32 0:38 / /data/home/anna/nas rw - cifs //nas/anna rw\n39 32 0:39 / /data/home/anna/a/nas rw - nfs4 nas:/a rw\n" +
		"40 30 0:40 / /opt/old rw - nfs4 nas:/old rw\n41 40 8:4 / /opt/old rw - ext4 /dev/sdd1 rw\n42 30 0:42 / /mnt/nas rw - nfs4 nas:/ rw\n"
	for _, dir := range []string{"/usr", "/etc", "/opt", "/srv", "/root", "/tmp", "/data/home"} {
		h.dir(dir, 0, 0, 0o755)
	}
	h.link("/home", "/data/home")
	h.link("/var/tmp", "/tmp")
	h.dir("/dev/shm", 0, 0, 0o1777)
	h.found, h.unfinished = []string{"/usr/bin/su", "/usr/local/bin/x"}, []string{"/data/home"}
	h.owners["/usr/bin/su"] = "util-linux"
	f, got := h.read(PartSetuid, testEnv(t), Input{})
	if want := []folder{{path: "/usr"}, {path: "/etc"}, {path: "/opt"}, {path: "/root", levels: 3}, {path: "/dev/shm"}, {path: "/data/home", levels: 3}}; !slices.Equal(h.searched, want) {
		t.Errorf("searched %+v, want %+v", h.searched, want)
	}
	if want := []SetuidFile{{"/usr/bin/su", "util-linux"}, {"/usr/local/bin/x", ""}}; !slices.Equal(f.Setuid.Files, want) || !slices.Equal(f.Setuid.Unfinished, h.unfinished) {
		t.Errorf("%+v, want %+v", f.Setuid, want)
	}
	// It names the drives that the search would have come to and that may hold
	// such files.
	if want := []string{"files below /data/home/anna/nas (cifs), /data/home/nas (nfs4), which may not answer"}; !slices.Equal(got.missed, want) {
		t.Errorf("missed %q, want %q", got.missed, want)
	}
	if h.walker.left != 1_000_000 || !slices.Contains(h.walker.mounted["/data/home/anna"], "nas") {
		t.Errorf("the search may look at %d entries and knows the mounts %v", h.walker.left, h.walker.mounted)
	}
	// Without dpkg's lists every file would seem to be nobody's.
	delete(h.nodes, dpkgInfo)
	if _, err := h.deps().readSetuid(t.Context(), testEnv(t), Input{}); err == nil {
		t.Error("the packages of files are known without dpkg's lists")
	}
}

// The search for files has 30 seconds, and ends early enough before the part
// does for a look at the packages.
func TestTheSearchEndsInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHost(t)
		for part, want := range map[time.Duration]time.Duration{partTime(PartSetuid): 30 * time.Second, 12 * time.Second: 7 * time.Second, time.Hour: 30 * time.Second} {
			ctx, cancel := context.WithTimeout(t.Context(), part)
			if _, err := h.deps().readSetuid(ctx, testEnv(t), Input{}); err != nil {
				t.Error(err)
			}
			if got := time.Until(h.until); got != want {
				t.Errorf("of %v the search has %v, want %v", part, got, want)
			}
			cancel()
		}
	})
}

// A file that cannot be read is named once, by a reason that says why, and
// the rest of its part counts.
func TestAFileThatCannotBeRead(t *testing.T) {
	h := sudoHost(t)
	long := strings.Repeat("# x\n", maxSmall)
	h.root("/etc/sudoers.d/10", "deploy ALL=NOPASSWD: ALL\n")
	h.root("/etc/apt/sources.list", "deb [trusted=yes] https://vendor.example/ stable main\n")
	h.file("/usr/local/bin/tool", 1000, 1000, 0o755, "")
	for _, name := range []string{"/etc/sudoers.d/long", "/etc/apt/sources.list.d/long.list", "/etc/systemd/system/long.service"} {
		h.root(name, long)
	}
	env := testEnv(t)
	env.Exec = aptConfig("")
	for part, file := range map[string]string{PartSudo: "/etc/sudoers.d/long", PartApt: "/etc/apt/sources.list.d/long.list", PartFiles: "/etc/systemd/system/long.service"} {
		f, got := h.read(part, env, Input{})
		if want := []string{file + " is larger than 262144 bytes"}; !slices.Equal(got.missed, want) {
			t.Errorf("%s: missed %q, want %q", part, got.missed, want)
		}
		if part == PartSudo && len(f.Sudo) != 3 || part == PartApt && len(f.Apt.Unsigned) != 1 || part == PartFiles && len(f.Files) != 1 {
			t.Errorf("%s: the other files were not read: %+v", part, f)
		}
	}
	// Nothing is known of sudo without its main file.
	h.root("/etc/sudoers", long)
	if _, err := h.deps().readSudo(t.Context(), env, Input{}); err == nil || reason(err) != "/etc/sudoers is larger than 262144 bytes" {
		t.Errorf("sudo's rules without /etc/sudoers: %v", err)
	}
}
