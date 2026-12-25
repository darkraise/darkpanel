package platform

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// execAllowed reports whether the production rules allow path with args,
// without running anything.
func execAllowed(path string, args ...string) bool {
	_, err := NewRunner(ProductionRules()).match(path, args)
	return err == nil
}

func TestProductionRules(t *testing.T) {
	compose := func(tail ...string) []string {
		return append([]string{"compose", "--project-directory", "/srv/a", "-p", "a"}, tail...)
	}
	type vec struct {
		args []string
		ok   bool
	}
	tests := map[string][]vec{
		"/usr/sbin/useradd": {
			{[]string{"--system", "--no-create-home", "--shell", "/usr/sbin/nologin", "darkpanel"}, true},
			{[]string{"--system", "--no-create-home", "--shell", "/usr/sbin/nologin", "darkpanel-derp"}, true},
			{[]string{"--system", "--no-create-home", "--shell", "/usr/sbin/nologin", "root"}, false},
			{[]string{"--system", "--shell", "/usr/sbin/nologin", "darkpanel"}, false},
			{[]string{"darkpanel"}, false},
			{[]string{"--create-home", "--user-group", "--shell", "/bin/bash", "--", "carol"}, true},
			{[]string{"--create-home", "--user-group", "--shell", "/usr/bin/zsh", "--", "_svc-1"}, true},
			{[]string{"--create-home", "--user-group", "--shell", "/bin/bash", "--", "root"}, false},
			{[]string{"--create-home", "--user-group", "--shell", "/bin/bash", "--", "darkpanel"}, false},
			{[]string{"--create-home", "--user-group", "--shell", "/bin/bash", "--", "Carol"}, false},
			{[]string{"--create-home", "--user-group", "--shell", "/bin/bash", "--", "-carol"}, false},
			{[]string{"--create-home", "--user-group", "--shell", "bash", "--", "carol"}, false},
			{[]string{"--create-home", "--user-group", "--shell", "/bin/../bin/bash", "--", "carol"}, false},
			{[]string{"--create-home", "--user-group", "--shell", "/bin/bash", "carol"}, false},
			{[]string{"--create-home", "--user-group", "--shell", "/bin/bash", "--groups", "sudo", "--", "carol"}, false},
		},
		"/usr/sbin/userdel": {
			{[]string{"darkpanel"}, true},
			{[]string{"darkpanel-derp"}, true},
			{[]string{"root"}, false},
			{[]string{"-r", "darkpanel"}, false},
			{[]string{"--", "alice"}, true},
			{[]string{"--remove", "--", "alice"}, true},
			{[]string{"--", "root"}, false},
			{[]string{"--remove", "--", "darkpanel"}, false},
			{[]string{"--force", "--", "alice"}, false},
			{[]string{"alice"}, false},
		},
		"/usr/sbin/usermod": {
			{[]string{"--expiredate", "1", "--", "alice"}, true},
			{[]string{"--expiredate", "", "--", "alice"}, true},
			{[]string{"--expiredate", "2027-01-01", "--", "alice"}, true},
			{[]string{"--expiredate", "", "--", "root"}, true},
			{[]string{"--expiredate", "1", "--", "root"}, false},
			{[]string{"--expiredate", "1", "--", "darkpanel"}, false},
			{[]string{"--expiredate", "tomorrow", "--", "alice"}, false},
			{[]string{"--password", "*", "--", "alice"}, true},
			{[]string{"--password", "$6$salt$hash", "--", "alice"}, false},
			{[]string{"--lock", "--", "alice"}, false},
			{[]string{"--expiredate", "1", "alice"}, false},
			{[]string{"--shell", "/bin/sh", "--", "alice"}, false},
		},
		"/usr/sbin/chpasswd": {{nil, true}, {[]string{"--encrypted"}, false}, {[]string{"--crypt-method", "MD5"}, false}},
		"/usr/bin/gpasswd": {
			{[]string{"--add", "alice", "sudo"}, true},
			{[]string{"--delete", "alice", "sudo"}, true},
			{[]string{"--add", "alice", "adm"}, false},
			{[]string{"--add", "darkpanel", "sudo"}, false},
			{[]string{"--add", "-r", "sudo"}, false},
			{[]string{"--administrators", "alice", "sudo"}, false},
		},
		"/usr/bin/passwd": {{[]string{"-S", "-a"}, true}, {[]string{"-S", "alice"}, false}, {[]string{"-d", "alice"}, false}},
		"/usr/sbin/ufw": {
			{[]string{"--force", "allow", "22/tcp"}, true},
			{[]string{"--dry-run", "delete", "3"}, true},
			{[]string{"reload"}, true},
			{[]string{"status"}, false},
			{[]string{"--force", "--dry-run", "allow", "22"}, false},
			{nil, false},
		},
		"/usr/sbin/iptables":  {{[]string{"--version"}, true}, {[]string{"-L"}, false}, {nil, false}},
		"/usr/sbin/ip6tables": {{[]string{"--version"}, true}, {[]string{"-S"}, false}},
		"/usr/bin/apt-mark": {
			{[]string{"hold", "tailscale"}, true},
			{[]string{"unhold", "tailscale"}, true},
			{[]string{"showhold"}, true},
			{[]string{"hold", "nginx"}, false},
		},
		"/usr/bin/dpkg": {{[]string{"--configure", "-a"}, true}, {[]string{"-i", "/tmp/x.deb"}, false}},
		"/usr/sbin/nft": {
			{[]string{"list", "tables"}, true},
			{[]string{"list", "table", "inet", "filter"}, true},
			{[]string{"list", "table", "inet", "a/b"}, false},
			{[]string{"list", "table", "inet", "-x"}, false},
			{[]string{"list", "table", "ip", "docker-user"}, true},
			{[]string{"list", "table", "foo", "filter"}, false},
			{[]string{"flush", "ruleset"}, false},
			{[]string{"-c", "-f", "-"}, true},
			{[]string{"-f", "-"}, true},
			{[]string{"-f", "/etc/nftables.conf"}, false},
			{[]string{"-c", "-f", "/etc/nftables.conf"}, false},
			{[]string{"-f", "-", "-c"}, false},
			{[]string{"-i"}, false},
			{[]string{"delete", "table", "inet", "darkpanel_docker"}, false},
		},
		"/usr/bin/docker": {
			{compose("-f", "/srv/a/c.yml", "up", "-d", "--no-build"), true},
			{compose("-f", "/srv/a/c.yml", "-f", "/srv/a/o.yml", "--env-file", "/srv/a/.env", "--profile", "web", "down"), true},
			{compose("-f", "/srv/a/c.yml", "pull"), true},
			{compose("-f", "/srv/a/c.yml", "restart"), true},
			{compose("-f", "/srv/a/c.yml", "config", "--format", "json"), true},
			{compose("-f", "/srv/a/c.yml", "config", "--format", "json", "--no-interpolate"), true},
			{compose("-f", "/srv/a/c.yml", "config", "--no-interpolate"), false},
			{compose("-f", "c.yml", "up", "-d", "--no-build"), false},
			{compose("up", "-d", "--no-build"), false},
			{compose("-f", "/srv/a/c.yml", "exec", "web", "sh"), false},
			{compose("-f", "/srv/a/c.yml", "up", "-d"), false},
			{compose("-f", "/srv/a/c.yml", "up", "-d", "--no-build", "--pull", "missing"), true},
			{compose("-f", "/srv/a/c.yml", "up", "-d", "--no-build", "--pull", "always"), false},
			{compose("-f", "/srv/a/c.yml", "pull", "--policy", "always"), false},
			{compose("-f", "/srv/a/c.yml", "--env-file", ".env", "down"), false},
			{[]string{"run", "alpine"}, false},
		},
		"/usr/bin/systemctl": {{[]string{"restart", "tailscaled.service"}, false}},
	}
	for _, dockerd := range []string{"/usr/bin/dockerd", "/usr/sbin/dockerd"} {
		tests[dockerd] = []vec{
			{[]string{"--validate", "--config-file=/etc/docker/daemon.json"}, true},
			{[]string{"--validate", "--config-file=/tmp/daemon.json"}, false},
			{[]string{"--validate"}, false},
			{[]string{"--config-file=/etc/docker/daemon.json"}, false},
			{nil, false},
		}
	}
	for _, family := range []string{"iptables", "ip6tables"} {
		for _, variant := range []string{"", "-legacy", "-nft"} {
			tests["/usr/sbin/"+family+variant+"-save"] = []vec{
				{[]string{"-t", "nat"}, true}, {[]string{"-t", "security"}, true}, {[]string{"-t", "bogus"}, false}, {[]string{"-t"}, false},
			}
			tests["/usr/sbin/"+family+variant+"-restore"] = []vec{
				{[]string{"-n"}, true}, {[]string{"-n", "-v"}, false}, {nil, false},
			}
		}
	}
	for path, vecs := range tests {
		for _, v := range vecs {
			if got := execAllowed(path, v.args...); got != v.ok {
				t.Errorf("%s %q allowed = %v, want %v", path, v.args, got, v.ok)
			}
		}
	}
}

func TestAptVectors(t *testing.T) {
	deb := TailscaleDebDir + "/tailscale_1.80.2_amd64.deb"
	tests := []struct {
		name  string
		got   []string
		words string // the spec's vector, word for word
	}{
		{"APT-1", AptUpdateTailscale(), "update -o DPkg::Lock::Timeout=120 -o Dir::Etc::sourcelist=/etc/apt/sources.list.d/tailscale.list " +
			"-o Dir::Etc::sourceparts=- -o APT::Get::List-Cleanup=0"},
		{"APT-2", AptInstallTailscale(), "install -o DPkg::Lock::Timeout=120 -y tailscale"},
		{"APT-3", AptInstallVersion("1.80.2"), "install -o DPkg::Lock::Timeout=120 -y --allow-downgrades tailscale=1.80.2"},
		{"APT-4", AptStageVersion("1.80.2"),
			"install -o DPkg::Lock::Timeout=120 -y --allow-downgrades --download-only --reinstall tailscale=1.80.2"},
		{"APT-5", AptInstallDeb(deb), "install -o DPkg::Lock::Timeout=120 -y --allow-downgrades " + deb},
		{"APT-6", AptRemoveTailscale(), "remove -o DPkg::Lock::Timeout=120 -y tailscale"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if want := strings.Fields(tt.words); !slices.Equal(tt.got, want) {
				t.Fatalf("vector %q, want %q", tt.got, want)
			}
			if !execAllowed("/usr/bin/apt-get", tt.got...) {
				t.Errorf("%q is refused", tt.got)
			}
			for i := range len(tt.got) - 1 {
				swapped := slices.Clone(tt.got)
				swapped[i], swapped[i+1] = swapped[i+1], swapped[i]
				if execAllowed("/usr/bin/apt-get", swapped...) {
					t.Errorf("the reordering %q is allowed", swapped)
				}
			}
		})
	}
	refused := map[string][]string{
		"a version outside the pattern":   AptInstallVersion("../x"),
		"an empty version":                AptStageVersion(""),
		"a version of 65 characters":      AptInstallVersion("1" + strings.Repeat("a", 64)),
		"a package outside the directory": AptInstallDeb("/tmp/x.deb"),
		"a file that is not a package":    AptInstallDeb(TailscaleDebDir + "/tailscale_1.80.2_amd64"),
		"a package in a subdirectory":     AptInstallDeb(TailscaleDebDir + "/sub/x.deb"),
		"a package without a name":        AptInstallDeb(TailscaleDebDir + "/.deb"),
		"another package":                 {"install", "-o", "DPkg::Lock::Timeout=120", "-y", "nginx"},
		"no arguments":                    nil,
	}
	for name, args := range refused {
		if execAllowed("/usr/bin/apt-get", args...) {
			t.Errorf("%s: %q is allowed", name, args)
		}
	}
}

func TestProductionRulesEnv(t *testing.T) {
	noninteractive := []string{"DEBIAN_FRONTEND=noninteractive"}
	system := []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_SUSPEND=1", "NEEDRESTART_MODE=l"}
	tests := []struct {
		path string
		args []string
		want []string
	}{
		{"/usr/bin/apt-get", AptInstallTailscale(), noninteractive},
		{"/usr/bin/apt-get", SystemAptRun("install", []string{"jq"}), system},
		{"/usr/bin/apt-get", SystemAptRead("dist-upgrade", nil, nil), system},
		{"/usr/bin/dpkg", []string{"--configure", "-a"}, noninteractive},
		{"/usr/bin/dpkg", SystemDpkgConfigure(), system},
		{"/usr/bin/dpkg", SystemDpkgAudit(), system},
		{"/usr/bin/dpkg-query", SystemDpkgQuery(), nil},
		{"/usr/sbin/needrestart", SystemNeedrestart(), nil},
		{"/usr/sbin/ufw", []string{"reload"}, nil},
		{"/usr/bin/docker", []string{"compose", "--project-directory", "/srv/a", "-p", "a", "-f", "/srv/a/c.yml", "down"}, []string{
			"DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config",
			"COMPOSE_EXPERIMENTAL_GIT_REMOTE=false", "COMPOSE_EXPERIMENTAL_OCI_REMOTE=false",
		}},
	}
	r := NewRunner(ProductionRules())
	for _, tt := range tests {
		rule, err := r.matchRule(tt.path, tt.args)
		if err != nil || !slices.Equal(rule.FixedEnv, tt.want) {
			t.Errorf("%s %q FixedEnv = %q, %v; want %q", tt.path, tt.args, rule.FixedEnv, err, tt.want)
		}
	}
}

func TestResticShapes(t *testing.T) {
	s3 := []string{"--repo", "s3:https://s3.example.com/bucket/prefix/host-a", "--cache-dir", ResticCacheDir, "--json"}
	sftpCmd := "sftp.command=ssh -F /dev/null backup@nas.example.com -p 22 -i /run/darkpanel-backup-a/key " +
		"-E /run/darkpanel-backup-a/ssh.log -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=30 -o ServerAliveInterval=60 -o ServerAliveCountMax=5 -o StrictHostKeyChecking=yes -o UserKnownHostsFile=/run/darkpanel-backup-a/known_hosts -s sftp"
	sftp := []string{"-o", sftpCmd, "--repo", "sftp:backup@nas.example.com:/srv/backups/host-a", "--cache-dir", ResticCacheDir}
	ipv6 := []string{"-o", strings.ReplaceAll(sftpCmd, "nas.example.com", "2001:db8::1"),
		"--repo", "sftp://backup@[2001:db8::1]//srv/backups/host-a", "--cache-dir", ResticCacheDir}
	with := func(globals []string, rest ...string) []string { return append(slices.Clone(globals), rest...) }
	id := "0123abcd"
	allowed := [][]string{
		with(s3, "init"),
		with(sftp, "init"),
		with(ipv6, "init"),
		with(s3, "cat", "config", "--no-lock"),
		with(s3, "cat", "config", "--retry-lock", "30m"),
		with(s3, "backup", "--retry-lock", "1m", "/srv/data"),
		with(s3, "cat", "lock", id, "--no-lock"),
		with(s3, "list", "locks"),
		with(s3, "unlock"),
		with(sftp, "unlock"),
		with(s3, "backup", "--tag", "darkpanel,plan:daily,kind:files", "--host", "h-1", "--exclude", "/var/cache/darkpanel-restic",
			"--exclude", "*.tmp", "--retry-lock", "30m", "/etc", "/srv/data"),
		with(s3, "backup", "--stdin", "--stdin-filename", "app.sql", "--tag", "kind:db", "--tag", "db:app", "--host", "h-1"),
		with(s3, "backup", "--stdin", "--stdin-filename", "pg1/My.App-1.pgdump", "--tag", "kind:db,instance:pg1,db:My.App-1", "--host", "h-1"),
		with(s3, "backup", "--stdin", "--stdin-filename", "my-1/_x.sql", "--tag", "kind:db", "--host", "h-1"),
		with(s3, "backup", "--stdin", "--stdin-filename", "pg1/globals.sql", "--tag", "kind:db", "--host", "h-1"),
		with(s3, "snapshots", "--no-lock"),
		with(s3, "snapshots", "--no-lock", "--tag", "plan:daily", "--host", "h-1", id),
		with(s3, "ls", "--no-lock", id),
		with(s3, "ls", "--no-lock", id, "/srv/data"),
		with(s3, "stats", "--no-lock", "--mode", "raw-data"),
		with(s3, "stats", "--no-lock", "--mode", "restore-size", id),
		with(s3, "forget", "--keep-daily", "7", "--keep-weekly", "4", "--tag", "plan:daily",
			"--group-by", "host,tags", "--prune", "--retry-lock", "30m"),
		with(s3, "forget", "--retry-lock", "30m", id, "89abcdef"),
		with(s3, "tag", "--add", "incomplete", "--retry-lock", "30m", id),
		with(s3, "prune", "--retry-lock", "30m"),
		with(s3, "check", "--retry-lock", "30m"),
		with(s3, "restore", id, "--target", "/var/lib/darkpanel-data/restores/r1"),
		with(s3, "restore", id+":/srv/data", "--target", "/srv/data", "--include", "/srv/data/a", "--delete"),
		with(s3, "dump", id, "/app.sql"),
		with(s3, "dump", "--no-lock", id, "/app.sql"),
		with(s3[:4], "--json", "snapshots", "--no-lock"),
	}
	for _, args := range allowed {
		if !execAllowed(ResticPath(), args...) {
			t.Errorf("refused: %q", args)
		}
	}
	refused := map[string][]string{
		"another binary path":      nil,
		"password file":            with(s3, "--password-file", "/etc/shadow", "init"),
		"password command":         with(s3, "snapshots", "--no-lock", "--password-command", "id"),
		"other -o option":          with(s3[:4], "-o", "s3.region=x", "init"),
		"sftp command shape":       with(sftp[2:], "-o", "sftp.command=sh -c id", "init"),
		"sftp key outside /run":    with(sftp[2:], "-o", strings.ReplaceAll(sftpCmd, "-i /run/darkpanel-backup-a/key", "-i /etc/key"), "init"),
		"sftp key dotdot":          with(sftp[2:], "-o", strings.ReplaceAll(sftpCmd, "/run/darkpanel-backup-a/key", "/run/../etc/key"), "init"),
		"sftp log outside /run":    with(sftp[2:], "-o", strings.ReplaceAll(sftpCmd, "-E /run/darkpanel-backup-a/ssh.log", "-E /etc/cron.d/x"), "init"),
		"sftp log dotdot":          with(sftp[2:], "-o", strings.ReplaceAll(sftpCmd, "/run/darkpanel-backup-a/ssh.log", "/run/../etc/cron.d/x"), "init"),
		"sftp port":                with(sftp[2:], "-o", strings.ReplaceAll(sftpCmd, "-p 22", "-p 70000"), "init"),
		"sftp without -o":          with(sftp[2:], "init"),
		"s3 with -o":               with(append([]string{"-o", sftpCmd}, s3...), "init"),
		"self-update":              with(s3, "self-update"),
		"mount":                    with(s3, "mount", "/mnt"),
		"no repo":                  {"--cache-dir", ResticCacheDir, "init"},
		"two repos":                with(s3, "--repo", "s3:https://x/y", "init"),
		"rclone repo":              {"--repo", "rclone:remote:path", "--cache-dir", ResticCacheDir, "init"},
		"local repo":               {"--repo", "/tmp/repo", "--cache-dir", ResticCacheDir, "init"},
		"other cache":              {"--repo", "s3:https://x/y", "--cache-dir", "/tmp", "init"},
		"no cache":                 {"--repo", "s3:https://x/y", "init"},
		"repo equals form":         {"--repo=s3:https://x/y", "--cache-dir", ResticCacheDir, "init"},
		"init operand":             with(s3, "init", "x"),
		"cat other":                with(s3, "cat", "masterkey", "--no-lock"),
		"cat config locks":         with(s3, "cat", "config"),
		"cat config both ways":     with(s3, "cat", "config", "--no-lock", "--retry-lock", "30m"),
		"cat lock waits":           with(s3, "cat", "lock", "89abcdef", "--retry-lock", "30m"),
		"prune gives up early":     with(s3, "prune", "--retry-lock", "1m"),
		"cat lock locks":           with(s3, "cat", "lock", id),
		"cat lock bad id":          with(s3, "cat", "lock", "latest", "--no-lock"),
		"cat lock no id":           with(s3, "cat", "lock", "--no-lock"),
		"list other":               with(s3, "list", "keys"),
		"list nothing":             with(s3, "list"),
		"unlock all":               with(s3, "unlock", "--remove-all"),
		"unlock operand":           with(s3, "unlock", id),
		"prune operand":            with(s3, "prune", id),
		"prune recovery":           with(s3, "prune", "--unsafe-recover-no-free-space", id),
		"backup relative path":     with(s3, "backup", "etc"),
		"backup no source":         with(s3, "backup", "--tag", "x"),
		"backup stdin and path":    with(s3, "backup", "--stdin", "--stdin-filename", "a.sql", "/etc"),
		"backup stdin no name":     with(s3, "backup", "--stdin"),
		"backup stdin parent":      with(s3, "backup", "--stdin", "--stdin-filename", "../x.sql"),
		"backup stdin climbs":      with(s3, "backup", "--stdin", "--stdin-filename", "pg1/../x.sql"),
		"backup stdin absolute":    with(s3, "backup", "--stdin", "--stdin-filename", "/etc/x.sql"),
		"backup stdin dot dot":     with(s3, "backup", "--stdin", "--stdin-filename", "pg1/.."),
		"backup stdin no ext":      with(s3, "backup", "--stdin", "--stdin-filename", "pg1/shop"),
		"backup stdin bad dir":     with(s3, "backup", "--stdin", "--stdin-filename", "-x/shop.sql"),
		"backup stdin space":       with(s3, "backup", "--stdin", "--stdin-filename", "pg1/a b.sql"),
		"backup files-from":        with(s3, "backup", "--files-from", "/etc/list"),
		"backup tag option":        with(s3, "backup", "--tag", "--password-command", "/etc"),
		"backup exclude option":    with(s3, "backup", "--exclude", "--password-command=id", "/etc"),
		"backup other retry":       with(s3, "backup", "--retry-lock", "1h", "/etc"),
		"backup two hosts":         with(s3, "backup", "--host", "a", "--host", "b", "/etc"),
		"snapshots without lock":   with(s3, "snapshots"),
		"ls without no-lock":       with(s3, "ls", id),
		"ls bad id":                with(s3, "ls", "--no-lock", "latest"),
		"stats no mode":            with(s3, "stats", "--no-lock"),
		"stats raw-data include":   with(s3, "stats", "--no-lock", "--mode", "raw-data", "--include", "/a"),
		"stats other mode":         with(s3, "stats", "--no-lock", "--mode", "files-by-contents"),
		"stats restore-size no id": with(s3, "stats", "--no-lock", "--mode", "restore-size"),
		"forget bad keep":          with(s3, "forget", "--keep-daily", "x"),
		"forget unknown option":    with(s3, "forget", "--keep-tag", "x"),
		"forget keep within":       with(s3, "forget", "--keep-within", "30d", "--tag", "pre-restore"),
		"tag every snapshot":       with(s3, "tag", "--add", "incomplete"),
		"tag nothing":              with(s3, "tag", id),
		"tag bad id":               with(s3, "tag", "--add", "incomplete", "latest"),
		"tag takes tags away":      with(s3, "tag", "--add", "x", "--remove", "plan:daily", id),
		"tag replaces tags":        with(s3, "tag", "--set", "x", id),
		"check read data":          with(s3, "check", "--read-data"),
		"restore no target":        with(s3, "restore", id),
		"restore relative target":  with(s3, "restore", id, "--target", "srv"),
		"restore relative sub":     with(s3, "restore", id+":srv", "--target", "/srv"),
		"restore two snapshots":    with(s3, "restore", id, id, "--target", "/srv"),
		"restore include star":     with(s3, "restore", id, "--target", "/srv", "--include", "/srv/*"),
		"restore include question": with(s3, "restore", id, "--target", "/srv", "--include", "/srv/a?"),
		"restore include bracket":  with(s3, "restore", id, "--target", "/srv", "--include", "/srv/[a]"),
		"restore include escape":   with(s3, "restore", id, "--target", "/srv", "--include", `/srv/a\b`),
		"restore delete all":       with(s3, "restore", id, "--target", "/srv/data", "--delete"),
		"restore delete onto root": with(s3, "restore", id+":/srv/data", "--target", "/", "--delete"),
		"dump relative":            with(s3, "dump", id, "app.sql"),
		"dump to a file":           with(s3, "dump", "--target", "/etc/app.sql", id, "/app.sql"),
		"dump another archive":     with(s3, "dump", "--no-lock", "--archive", "zip", id, "/app"),
		"dump no path":             with(s3, "dump", "--no-lock", id),
		"command option first":     with(s3, "--no-lock", "snapshots"),
		"double dash":              with(s3, "backup", "--", "/etc"),
		"empty":                    {},
	}
	for name, args := range refused {
		path := ResticPath()
		if name == "another binary path" {
			path, args = "/usr/bin/restic", with(s3, "init")
		}
		if execAllowed(path, args...) {
			t.Errorf("%s: allowed %s %q", name, path, args)
		}
	}
}

// TestResticSubsetSize: restic 0.20.0's stats has no --include, so the size
// of chosen paths comes from a recursive listing of them; a listing that is
// not recursive stays one directory.
func TestResticSubsetSize(t *testing.T) {
	globals := []string{"--repo", "s3:https://s3.example.com/bucket/prefix/host-a", "--cache-dir", ResticCacheDir, "--json"}
	with := func(rest ...string) []string { return append(slices.Clone(globals), rest...) }
	id := "0123abcd"
	for _, tt := range []struct {
		name string
		args []string
		want bool
	}{
		{"recursive listing of two paths", with("ls", "--no-lock", "--recursive", id, "/a", "/b"), true},
		{"recursive listing of one path", with("ls", "--no-lock", "--recursive", id, "/srv/data"), true},
		{"listing of the root", with("ls", "--no-lock", id), true},
		{"listing of one directory", with("ls", "--no-lock", id, "/srv/data"), true},
		{"whole-snapshot size", with("stats", "--no-lock", "--mode", "restore-size", id), true},
		{"two paths without --recursive", with("ls", "--no-lock", id, "/a", "/b"), false},
		{"recursive listing without a path", with("ls", "--no-lock", "--recursive", id), false},
		{"recursive listing of a relative path", with("ls", "--no-lock", "--recursive", id, "a"), false},
		{"recursive listing of a climbing path", with("ls", "--no-lock", "--recursive", id, "/a/../etc"), false},
		{"recursive listing without --no-lock", with("ls", "--recursive", id, "/a"), false},
		{"recursive listing without an id", with("ls", "--no-lock", "--recursive", "/a", "/b"), false},
		{"stats with --include", with("stats", "--no-lock", "--mode", "restore-size", id, "--include", "/a"), false},
		{"stats of a subfolder", with("stats", "--no-lock", "--mode", "restore-size", id+":/a"), false},
	} {
		if got := execAllowed(ResticPath(), tt.args...); got != tt.want {
			t.Errorf("%s: allowed = %v, want %v (%q)", tt.name, got, tt.want, tt.args)
		}
	}
}

// TestComposeRemoveOrphans: up --remove-orphans runs only for a project
// directory in the stacks or databases tree, where the module owns every
// container of the project.
func TestComposeRemoveOrphans(t *testing.T) {
	up := func(dir, project string, orphans bool) []string {
		args := []string{"compose", "--project-directory", dir, "-p", project, "-f", dir + "/compose.yaml", "up", "-d", "--no-build"}
		if orphans {
			args = append(args, "--remove-orphans")
		}
		return args
	}
	for _, tc := range []struct {
		dir     string
		orphans bool
		ok      bool
	}{
		{"/var/lib/darkpanel-data/stacks/shop/repo", true, true},
		{"/var/lib/darkpanel-data/databases/pg1", true, true},
		{"/srv/shop", true, false},
		{"/var/lib/darkpanel-data/stacks", true, false},
		{"/var/lib/darkpanel-data/restores/x", true, false},
		{"/var/lib/darkpanel-data/stacksx/shop", true, false},
		{"/srv/shop", false, true},
		{"/var/lib/darkpanel-data/stacks/shop/repo", false, true},
	} {
		args := up(tc.dir, "shop", tc.orphans)
		if got := execAllowed("/usr/bin/docker", args...); got != tc.ok {
			t.Errorf("%q allowed = %v, want %v", args, got, tc.ok)
		}
	}
}

// TestComposeServices: up and pull may name services, only after --, so that
// none is read as an option. An up of some leaves out what they depend on, and
// may keep how many containers each has.
func TestComposeServices(t *testing.T) {
	const srv, stack = "/srv/shop", "/var/lib/darkpanel-data/stacks/shop/repo"
	for _, tc := range []struct {
		dir, verb string
		ok        bool
	}{
		{srv, "pull -- web", true},
		{srv, "pull -- web db.v1_x-2", true},
		{srv, "pull -- --all -v", true}, // names, as Compose allows them
		{srv, "pull --", false},
		{srv, "pull web", false},
		{srv, "pull --no-deps -- web", false},
		{srv, "pull --policy always -- web db", true},
		{srv, "pull --policy always --ignore-pull-failures -- web", true},
		{srv, "pull --ignore-pull-failures -- web", false},
		{srv, "pull --policy missing -- web", false},
		{srv, "up -d --no-build --pull missing --no-deps --scale=web=3 -- web", true},
		{srv, "up -d --no-build --pull always --no-deps -- web", false},
		{srv, "up -d --no-build --no-deps -- web db", true},
		{srv, "up -d --no-build --pull missing --force-recreate --no-deps -- web db", true},
		{srv, "up -d --no-build --pull missing --force-recreate --no-deps --scale=web=3 -- web", true},
		{srv, "up -d --no-build --pull missing --no-start --force-recreate --no-deps -- web db", true},
		{srv, "up -d --no-build --no-start --no-deps -- web", false},
		{srv, "up -d --no-build --no-start", false},
		{srv, "up -d --no-build --force-recreate -- web", false},
		{srv, "up -d --no-build --force-recreate", false},
		{srv, "up -d --no-build --force-recreate --scale=web=3 -- web", false},
		{srv, "up -d --no-build --no-deps --force-recreate -- web", false},
		{srv, "pull --force-recreate -- web", false},
		{srv, "up -d --no-build --no-deps --scale=web=3 --scale=db=1 -- web db", true},
		{srv, "up -d --no-build --no-deps", false},
		{srv, "up -d --no-build --no-deps --", false},
		{srv, "up -d --no-build --no-deps --scale=web=3", false},
		{srv, "up -d --no-build -- web", false},
		{srv, "up -d --no-build web", false},
		{srv, "up -d --no-deps -- web", false},
		{srv, "up -d --no-build --no-deps --scale=web -- web", false},
		{srv, "up -d --no-build --no-deps --scale=web=3=4 -- web", false},
		{srv, "up -d --no-build --no-deps --scale=web=-1 -- web", false},
		{srv, "up -d --no-build --no-deps --build -- web", false},
		{srv, "up -d --no-build --scale=web=3 --no-deps -- web", false},
		{srv, "up -d --no-build --no-deps -- we/b", false},
		{srv, "up -d --no-build --remove-orphans --no-deps -- web", false},
		{stack, "up -d --no-build --remove-orphans --no-deps -- web", true},
		{stack, "up -d --no-build --pull missing --remove-orphans --no-deps -- web", true},
		{stack, "up -d --no-build --pull missing --remove-orphans", true},
		{srv, "up -d --no-build --pull missing --remove-orphans", false},
		{srv, "down --no-deps -- web", false},
		{srv, "down -- web", false},
		{srv, "restart -- web", false},
		{srv, "config --format json -- web", false},
	} {
		args := append([]string{"compose", "--project-directory", tc.dir, "-p", "shop", "-f", tc.dir + "/compose.yaml"}, strings.Fields(tc.verb)...)
		if got := execAllowed("/usr/bin/docker", args...); got != tc.ok {
			t.Errorf("%q allowed = %v, want %v", args, got, tc.ok)
		}
	}
	if execAllowed("/usr/bin/docker", "compose", "--project-directory", srv, "-p", "shop", "-f", srv+"/compose.yaml", "pull", "--", "") {
		t.Error("a pull that names an empty service is allowed")
	}
}

// TestComposeConfigHash: config --hash takes only the literal "*", so a
// run hashes every service and names no other argument.
func TestComposeConfigHash(t *testing.T) {
	base := []string{"compose", "--project-directory", "/srv/shop", "-p", "shop", "-f", "/srv/shop/compose.yaml", "--env-file", "/srv/shop/.env"}
	for _, tc := range []struct {
		verb []string
		ok   bool
	}{
		{[]string{"config", "--hash", "*"}, true},
		{[]string{"config", "--hash", "*", "--no-interpolate"}, false},
		{[]string{"config", "--hash", "web"}, false},
		{[]string{"config", "--hash"}, false},
		{[]string{"config", "--hash", "*", "web"}, false},
	} {
		args := append(slices.Clone(base), tc.verb...)
		if got := execAllowed("/usr/bin/docker", args...); got != tc.ok {
			t.Errorf("%q allowed = %v, want %v", args, got, tc.ok)
		}
	}
}

// TestGitShapes: git runs only the stacks module's shapes, on a
// checkout in the stacks tree, with the stack's URL and an explicit refspec.
func TestGitShapes(t *testing.T) {
	const dir = "/var/lib/darkpanel-data/stacks/shop/repo"
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const sha2 = "89abcdef0123456789abcdef0123456789abcdef"
	url := "https://git.example.com/acme/shop.git"
	clone := func(branch, url, dir string) []string {
		return []string{"clone", "--branch", branch, "--single-branch", "--no-tags", "--no-checkout", "--", url, dir}
	}
	fetch := func(dir, url, refspec string) []string {
		return []string{"-C", dir, "fetch", "--prune", "--no-tags", "--", url, refspec}
	}
	refspec := "+refs/heads/main:refs/remotes/origin/main"
	allowed := [][]string{
		clone("main", url, dir),
		clone("release/2.x", "ssh://git@git.example.com:2222/acme/shop.git", dir),
		clone("main", "git@github.com:acme/shop.git", dir),
		fetch(dir, url, refspec),
		fetch(dir, "git@github.com:acme/shop.git", "+refs/heads/release/2.x:refs/remotes/origin/release/2.x"),
		{"-C", dir, "rev-parse", "refs/remotes/origin/main"},
		{"-C", dir, "rev-parse", "HEAD"},
		{"-C", dir, "rev-parse", sha},
		{"-C", dir, "log", GitLogFormat, "-n", "50", sha + ".." + sha2},
		{"-C", dir, "archive", "--format=tar", sha},
		{"-C", dir, "checkout", "--force", "--detach", sha},
		{"-C", dir, "ls-files", "-z", "-t", "-s", "--modified", "--others", "--directory", "--no-empty-directory"},
		{"-C", dir, "diff-index", "--cached", "--no-renames", "--diff-filter=ADMT", "-z", sha},
	}
	for _, args := range allowed {
		if !execAllowed(GitPath, args...) {
			t.Errorf("refused: %q", args)
		}
	}
	refused := map[string][]string{
		"clean":                    {"-C", dir, "clean", "-fdx"},
		"submodule":                {"-C", dir, "submodule", "update", "--init"},
		"-c on the vector":         append([]string{"-c", "core.hooksPath=/tmp/h"}, clone("main", url, dir)...),
		"-c after -C":              {"-C", dir, "-c", "protocol.file.allow=always", "fetch", "--prune", "--no-tags", "--", url, refspec},
		"--upload-pack":            {"clone", "--upload-pack", "touch /tmp/x", "--branch", "main", "--single-branch", "--no-tags", "--no-checkout", "--", url, dir},
		"clone elsewhere":          clone("main", url, "/srv/shop"),
		"clone into the tree root": clone("main", url, "/var/lib/darkpanel-data/stacks"),
		"clone into data":          clone("main", url, "/var/lib/darkpanel-data/stacks/shop/data"),
		"climbing dir":             clone("main", url, "/var/lib/darkpanel-data/stacks/shop/../../etc/repo"),
		"fetch elsewhere":          fetch("/srv/shop", url, refspec),
		"checkout elsewhere":       {"-C", "/etc", "checkout", "--force", "--detach", sha},
		"ext transport":            clone("main", "ext::sh -c touch% /tmp/x", dir),
		"file transport":           clone("main", "file:///srv/repo", dir),
		"local path":               clone("main", "/srv/repo", dir),
		"git transport":            clone("main", "git://git.example.com/shop", dir),
		"option as url":            clone("main", "--upload-pack=touch", dir),
		"option as branch":         clone("--upload-pack=x", url, dir),
		"branch with ..":           clone("a..b", url, dir),
		"no --":                    {"clone", "--branch", "main", "--single-branch", "--no-tags", "--no-checkout", url, dir},
		"checkout with files":      {"clone", "--branch", "main", "--single-branch", "--no-tags", "--", url, dir},
		"fetch without refspec":    {"-C", dir, "fetch", "--prune", "--no-tags", "--", url},
		"fetch of a remote name":   {"-C", dir, "fetch", "--prune", "--no-tags", "origin"},
		"refspec into heads":       fetch(dir, url, "+refs/heads/main:refs/heads/main"),
		"refspec of two branches":  fetch(dir, url, "+refs/heads/main:refs/remotes/origin/other"),
		"refspec of tags":          fetch(dir, url, "+refs/tags/*:refs/tags/*"),
		"fetch with tags":          {"-C", dir, "fetch", "--prune", "--tags", "--", url, refspec},
		"rev-parse an option":      {"-C", dir, "rev-parse", "--git-dir"},
		"rev-parse of two refs":    {"-C", dir, "rev-parse", "HEAD", sha},
		"log of another format":    {"-C", dir, "log", "--format=%H %ae", "-n", "50", sha + ".." + sha2},
		"log of more commits":      {"-C", dir, "log", GitLogFormat, "-n", "5000", sha + ".." + sha2},
		"log of a ref range":       {"-C", dir, "log", GitLogFormat, "-n", "50", "HEAD..refs/remotes/origin/main"},
		"archive to a file":        {"-C", dir, "archive", "--format=tar", "-o", "/etc/x", sha},
		"archive of a remote":      {"-C", dir, "archive", "--remote", url, "--format=tar", sha},
		"archive of a ref":         {"-C", dir, "archive", "--format=tar", "HEAD"},
		"checkout of a branch":     {"-C", dir, "checkout", "--force", "main"},
		"checkout of a path":       {"-C", dir, "checkout", "--force", "--detach", sha, "--", "compose.yaml"},
		"short sha":                {"-C", dir, "checkout", "--force", "--detach", "0123abcd"},
		"config":                   {"-C", dir, "config", "core.hooksPath", "/tmp"},
		"listing elsewhere":        {"-C", "/etc", "ls-files", "-z", "-t", "-s", "--modified", "--others", "--directory", "--no-empty-directory"},
		"listing by a file":        {"-C", dir, "ls-files", "-z", "-t", "-s", "--modified", "--others", "--directory", "--exclude-from=/etc/shadow"},
		"diff-index of a ref":      {"-C", dir, "diff-index", "--cached", "--no-renames", "--diff-filter=ADMT", "-z", "HEAD"},
		"diff-index with a patch":  {"-C", dir, "diff-index", "--cached", "--no-renames", "--diff-filter=ADMT", "-p", sha},
		"no arguments":             {},
	}
	for name, args := range refused {
		if execAllowed(GitPath, args...) {
			t.Errorf("%s: allowed %q", name, args)
		}
	}
}

// TestGitEnvNames: a git call may set the fixed configuration and ssh
// command as plain values and only the last configuration value, which
// carries an HTTPS token, as a secret.
func TestGitEnvNames(t *testing.T) {
	var rule ExecRule
	for _, r := range ProductionRules() {
		if r.Path == GitPath {
			rule = r
		}
	}
	want := []string{"GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_GLOBAL", "GIT_TERMINAL_PROMPT", "GIT_CONFIG_COUNT"}
	for i := range 8 {
		want = append(want, "GIT_CONFIG_KEY_"+strconv.Itoa(i))
	}
	for i := range 7 {
		want = append(want, "GIT_CONFIG_VALUE_"+strconv.Itoa(i))
	}
	want = append(want, "GIT_SSH_COMMAND")
	if !slices.Equal(slices.Sorted(slices.Values(rule.Env)), slices.Sorted(slices.Values(want))) {
		t.Errorf("Env = %q, want %q", rule.Env, want)
	}
	if !slices.Equal(rule.SecretEnv, []string{"GIT_CONFIG_VALUE_7"}) {
		t.Errorf("SecretEnv = %q, want only GIT_CONFIG_VALUE_7", rule.SecretEnv)
	}
	if len(rule.FixedEnv) != 0 {
		t.Errorf("FixedEnv = %q, want none", rule.FixedEnv)
	}
}

// gateHead declares and deletes Darkpanel's table for Docker, which removes it
// whether or not it is there; gateScript goes on to write it, with a rule of
// every form.
const (
	gateHead = `# Written by Darkpanel (firewall.docker); Darkpanel rewrites this file.
table inet darkpanel_docker {
}
delete table inet darkpanel_docker
`
	gateScript = gateHead + `table inet darkpanel_docker {
	chain gate {
		type filter hook forward priority filter - 10; policy accept;
		meta mark set meta mark & 0xfeffffff
		ct state established,related accept
		iifname "docker0" meta mark set meta mark | 0x01000000 accept
		iifname "br-*" jump from-bridge
		ip saddr 10.0.0.0/8 jump private
		ip6 saddr fc00::/7 jump private
		iifname "eth*" ip daddr 10.8.0.2 tcp dport 22 ct status dnat ct original ip daddr 203.0.113.1 ct original proto-dst 2222 accept
		ip6 daddr fd00:8::2 meta l4proto 17 ct status dnat ct original ip6 daddr 2001:db8:1::1 accept
		ct status dnat jump bindings
		oifname "docker0" jump deny
		oifname "br-lan" accept
	}

	chain from-bridge {
		iifname "br-lan" return
		meta mark set meta mark | 0x01000000 accept
	}

	chain private {
		accept
	}

	chain bindings {
		ip daddr 172.17.0.2 tcp dport 80 ct original proto-dst 8080 jump dp-b-76d26265fc2a
		jump deny
	}

	chain dp-b-76d26265fc2a {
		ip saddr 203.0.113.0/24 jump deny
		accept
	}

	chain deny {
		limit rate 3/minute burst 10 packets log prefix "[DARKPANEL DOCKER DENY] "
		drop
	}
}
`
)

// TestExecGateScript: nft reads from Darkpanel only what loads or removes its
// one table for Docker.
func TestExecGateScript(t *testing.T) {
	r := NewRunner(ProductionRules())
	refused := func(script string) bool {
		t.Helper()
		check, err := r.matchRule("/usr/sbin/nft", []string{"-c", "-f", "-"})
		if err != nil || check.Stdin == nil {
			t.Fatalf("nft -c -f -: %v, or its input is not checked", err)
		}
		load, err := r.matchRule("/usr/sbin/nft", []string{"-f", "-"})
		if err != nil || load.Stdin == nil {
			t.Fatalf("nft -f -: %v, or its input is not checked", err)
		}
		cerr, lerr := check.Stdin([]byte(script)), load.Stdin([]byte(script))
		if (cerr == nil) != (lerr == nil) {
			t.Errorf("nft -c -f - takes it %v, nft -f - %v", cerr == nil, lerr == nil)
		}
		return lerr != nil
	}
	for name, script := range map[string]string{"the table": gateScript, "its removal": gateHead, "without a comment": gateScript[strings.Index(gateScript, "table"):]} {
		if refused(script) {
			t.Errorf("%s is refused", name)
		}
	}
	const drop = "\t\tdrop\n"
	in := func(rule string) string { return strings.Replace(gateScript, drop, rule+"\n", 1) }
	for name, script := range map[string]string{
		"nothing":                         "",
		"another table":                   strings.Replace(gateScript, gateHead+"table inet darkpanel_docker", gateHead+"table inet filter", 1),
		"the table in another family":     strings.ReplaceAll(gateScript, "table inet", "table ip"),
		"another table deleted":           strings.Replace(gateScript, "delete table inet darkpanel_docker", "delete table inet filter", 1),
		"a third table":                   gateScript + "table inet darkpanel_docker {\n}\n",
		"the table without its removal":   strings.TrimPrefix(gateScript, gateHead),
		"flush":                           gateHead + "flush ruleset\n",
		"flush first":                     "flush ruleset\n" + gateScript,
		"flush after the end":             gateScript + "flush ruleset\n",
		"a comment after the end":         gateScript + "# end\n",
		"include":                         "include \"/etc/nftables.conf\"\n" + gateScript,
		"include in a chain":              in("\t\tinclude \"/etc/nftables.conf\""),
		"flush in a chain":                in("\t\tflush ruleset"),
		"a chain left open":               strings.Replace(gateScript, "\t}\n}\n", "}\n", 1),
		"the table left open":             strings.TrimSuffix(gateScript, "}\n"),
		"no line break at the end":        strings.TrimSuffix(gateScript, "\n"),
		"a rule outside a chain":          strings.Replace(gateScript, "\tchain gate {\n", "\t\taccept\n\tchain gate {\n", 1),
		"another hook":                    strings.Replace(gateScript, "hook forward", "hook input", 1),
		"another policy":                  strings.Replace(gateScript, "policy accept", "policy drop", 1),
		"a chain name with a blank":       strings.Replace(gateScript, "chain private", "chain pri vate", 1),
		"a block on one line":             strings.Replace(gateScript, "\tchain private {\n", "\tchain other { drop; }\n\tchain private {\n", 1),
		"a second statement on a line":    in("\t\tdrop; flush ruleset"),
		"a block closed in a rule":        in("\t\tdrop } } flush ruleset"),
		"a set":                           in("\t\tip saddr { 192.0.2.1, 192.0.2.2 } drop"),
		"a named set":                     in("\t\tip saddr @banned drop"),
		"a variable":                      in("\t\tip saddr $banned drop"),
		"a comment behind a rule":         in("\t\tdrop # all"),
		"a rule that goes on":             in("\t\tdrop \\"),
		"a carriage return":               in("\t\tdrop\r"),
		"a control character in comments": strings.Replace(gateScript, "# Written", "#\x00Written", 1),
		"a string that does not end":      in("\t\tiifname \"eth0 drop"),
		"another rule":                    in("\t\tcounter drop"),
		"a rule at a chain's depth":       in("\tdrop"),
	} {
		if script == gateScript {
			t.Fatalf("%s: the script is not changed", name)
		}
		if !refused(script) {
			t.Errorf("%s is allowed", name)
		}
	}
}
