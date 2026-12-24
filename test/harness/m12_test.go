//go:build harness

package harness

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/jobs"
	"github.com/darkraise/darkpanel/internal/modules/stacks"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/update"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

// The deadlines of TestM12 and TestM12Databases. Each workflow step's -timeout
// keeps 10 minutes more for the cleanups that stop the VMs.
const (
	m12Deadline          = 105 * time.Minute
	m12DatabasesDeadline = 105 * time.Minute
)

// TestM12 is the M12 harness job but for the databases: backups with the pinned
// restic to a real S3 server and a real sshd, Compose stacks from a Git server,
// image updates from a registry, sign-ins to one with passwords, and an
// uninstall with a rebuilt host, through the API on a real agent of -os. The
// workflow selects it with -run, -os, -m2 and -m12.
func TestM12(t *testing.T) {
	r := m12Start(t, m12Deadline)
	m12Steps(t, []m12Step{
		{"setup", true, r.setup},
		{"backups", false, r.backups},
		{"instances", false, r.instances},
		{"stacks", false, r.stacks},
		{"images", false, r.images},
		{"registry", false, r.registrySignIn},
		// Last: it takes the agent's host apart and enrolls it anew.
		{"uninstall", false, r.uninstall},
	})
}

// TestM12Databases is the part of the M12 harness job about managed PostgreSQL
// and MySQL instances, their dumps and their restores. It needs -databases-test
// beside what TestM12 needs.
func TestM12Databases(t *testing.T) {
	r := m12Start(t, m12DatabasesDeadline)
	m12Steps(t, []m12Step{
		{"setup", true, r.setup},
		{"files", false, r.files},
		{"databases", false, r.databases},
	})
}

// m12Start boots a lab and installs the harness build within deadline, which
// bounds the whole test. It skips the test unless -os, -m2 and -m12 are given.
func m12Start(t *testing.T, deadline time.Duration) *m12Run {
	t.Helper()
	if *osFlag == "" || *m2Flag == "" || !*m12Flag {
		t.Skip("no -os, -m2 or -m12 given: the VM tests run in .github/workflows/harness.yml")
	}
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	t.Cleanup(cancel)
	return &m12Run{m11Run: m11Run{ctx: ctx, f: m12Lab(ctx, t)}}
}

// m12Lab is m5dLab with an agent that has the memory for an S3 server and
// three database instances.
func m12Lab(ctx context.Context, t *testing.T) *fleet {
	t.Helper()
	lab := NewLab(t)
	o, targetImg, scannerImg := harnessImages(ctx, t)
	key, err := vm.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	cfgs := m5Configs(lab, o, targetImg, scannerImg, key)
	cfgs[1].MemoryMiB = 4096
	vms := lab.Boot(ctx, t, cfgs)
	f := &fleet{os: o, controller: vms[0], agent: vms[1], scanner: vms[2]}
	serveReleases(ctx, t, f)
	scenarioInstall(ctx, t, f)
	return f
}

// setup makes what the scenarios back up to: an S3 server whose certificate
// the host trusts, an account sshd serves SFTP to, and the host's repository
// at a destination on each.
func (r *m12Run) setup(t *testing.T) {
	for _, m := range []string{"docker", "backups", "databases", "stacks"} {
		r.waitUsable(t, m)
	}
	r.gitServer(t)
	minio, err := m3dxImage("minio")
	if err != nil {
		t.Fatal(err)
	}
	for _, image := range []string{minio, m12PGOld, m12MySQL84, m12MySQL97} {
		r.retry(t, "docker pull --quiet "+image)
	}
	r.root(t, "docker tag "+m12PGOld+" "+m12PGTag+" && mkdir -p "+m12Dir)

	now := time.Now()
	ca, cert, key, err := m12Certs(now.Add(-time.Hour), now.Add(48*time.Hour), net.IPv4(127, 0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	r.accessKey, r.secretKey = rand.Text(), rand.Text()
	r.root(t, "mkdir -p /etc/m12/certs "+m12MinIOData+"/"+m12Bucket)
	r.put(t, "/usr/local/share/ca-certificates/m12-lab.crt", "0644", ca)
	r.put(t, "/etc/m12/certs/public.crt", "0644", cert)
	r.put(t, "/etc/m12/certs/private.key", "0600", key)
	r.put(t, "/etc/m12/minio.env", "0600", []byte("MINIO_ROOT_USER="+r.accessKey+"\nMINIO_ROOT_PASSWORD="+r.secretKey+"\n"))
	r.root(t, "update-ca-certificates >/dev/null")
	r.root(t, "docker run -d --name "+m12MinIO+" --restart always --env-file /etc/m12/minio.env -p "+m12MinIOAddr+":9000"+
		" -v /etc/m12/certs:/certs:ro -v "+m12MinIOData+":/data "+minio+" server /data --certs-dir /certs --address :9000")
	r.waitS3(t)
	r.s3 = r.s3Destination(t, "m12-s3", "fleet")

	r.sftp = r.sftpDestination(t)

	for _, id := range []string{r.s3, r.sftp} {
		r.reachable(t, id)
	}
	if got := r.root(t, "stat -c '%F %a %U:%G' "+platform.ResticPath()); got != "regular file 755 root:root" {
		t.Errorf("the agent's restic is a %s, want a regular file 755 root:root", got)
	}
	r.s3Kit, r.sftpKit = r.repository(t, r.s3), r.repository(t, r.sftp)
}

// gitServer makes the account m12git, whose home holds the repositories that
// commit writes and sshd serves.
func (r *m12Run) gitServer(t *testing.T) {
	t.Helper()
	r.retry(t, "command -v git >/dev/null || DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=120 install -y -q git >/dev/null")
	r.root(t, "useradd -m -s /bin/bash m12git && install -d -m 0700 -o m12git -g m12git /home/m12git/.ssh")
}

// sftpDestination creates a destination that the agent's own sshd serves.
func (r *m12Run) sftpDestination(t *testing.T) string {
	t.Helper()
	r.root(t, "useradd -m -s /bin/bash m12sftp && install -d -m 0700 -o m12sftp -g m12sftp /home/m12sftp/.ssh")
	var d controller.Destination
	r.applyOn(t, "", "backups.destination.create", controller.DestinationInput{Name: "m12-sftp", Kind: controller.KindSFTP,
		SFTP: &controller.SFTPInput{Host: "127.0.0.1", User: "m12sftp", BasePath: "/home/m12sftp/backups", KnownHosts: r.hostKey(t)}}, &d)
	if d.SFTP == nil || d.SFTP.PublicKey == "" {
		t.Fatal("the SFTP destination shows no public key")
	}
	r.authorize(t, "m12sftp", d.SFTP.PublicKey)
	return d.ID
}

// reachable waits until the agent reaches destination. The first test on a
// host downloads the pinned restic.
func (r *m12Run) reachable(t *testing.T, destination string) {
	t.Helper()
	r.eventually(t, 5*time.Minute, func(ctx context.Context) error {
		var p controller.ProbeResult
		in := controller.DestinationTestInput{Destination: destination, HostID: r.f.agentID}
		if err := r.f.api.Read(ctx, "", "backups.destination.test/v1", in, &p); err != nil {
			return err
		}
		if p.Result != "reachable" {
			return fmt.Errorf("harness: destination %s is %s: %s", destination, p.Result, p.Detail)
		}
		return nil
	})
}

// s3Destination creates a destination in the lab's bucket below prefix.
func (r *m12Run) s3Destination(t *testing.T, name, prefix string) string {
	t.Helper()
	var d controller.Destination
	r.applyOn(t, "", "backups.destination.create", controller.DestinationInput{Name: name, Kind: controller.KindS3,
		S3: &controller.S3Input{Endpoint: "https://" + m12MinIOAddr, Bucket: m12Bucket, Prefix: prefix,
			AccessKeyID: r.accessKey, SecretKey: r.secretKey}}, &d)
	return d.ID
}

// repository makes the agent's repository at destination and returns its
// recovery kit, whose password may not be printed.
func (r *m12Run) repository(t *testing.T, destination string) controller.Kit {
	t.Helper()
	ch := r.applyOn(t, "", "backups.repo.init", controller.InitInput{HostID: r.f.agentID, Destination: destination}, nil)
	var kit controller.Kit
	r.take(t, ch.ID, &kit)
	if kit.Password == "" || kit.Location == "" || kit.ResticVersion != platform.ToolPins["restic"].Version {
		t.Fatalf("the recovery kit of %s names location %q, restic %q and a password: %t", destination, kit.Location, kit.ResticVersion, kit.Password != "")
	}
	return kit
}

// hostKey is the known_hosts line of the agent's own sshd.
func (r *m12Run) hostKey(t *testing.T) string {
	t.Helper()
	return "127.0.0.1 " + r.root(t, "cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub")
}

// authorize lets the private half of the public key line sign user in.
func (r *m12Run) authorize(t *testing.T, user, line string) {
	t.Helper()
	file := "/home/" + user + "/.ssh/authorized_keys"
	r.root(t, "printf '%s\\n' "+m3Quote(strings.TrimSpace(line))+" >> "+file+" && chown "+user+": "+file+" && chmod 0600 "+file)
}

const (
	m12Files   = m12Dir + "/files"
	m12Stopper = "m12-stopper" // the container of the volume m12-stop
	m12Live    = "m12-live"    // the container of the volume of that name
)

func (r *m12Run) backups(t *testing.T) {
	if r.s3 == "" || r.sftp == "" {
		t.Fatal("the setup made no repository")
	}
	r.sources(t)
	m12Steps(t, []m12Step{
		{"timer", true, r.backupTimer},
		{"restores", false, r.backupRestores},
		{"agent-restart", false, r.backupAgentRestart},
		{"agent-stopped", false, r.backupAgentStopped},
		{"agent-update", false, r.backupAgentUpdate},
		{"reboot", false, r.backupReboot},
		{"recovery-kit", false, r.backupKit},
		{"locked", false, r.backupLocked},
		{"root", false, r.backupRoot},
		{"reads", false, r.backupReads},
		// Last: a run that cannot get past a killed one holds the host's
		// backup lock.
		{"killed", false, r.backupKilled},
	})
}

// sources makes what the plan m12-files backs up: files, and two volumes that
// a container each uses.
func (r *m12Run) sources(t *testing.T) {
	t.Helper()
	r.root(t, "mkdir -p "+m12Files+"/sub && cd "+m12Files+` && head -c 64M /dev/urandom > random.bin && echo first > note.txt && : > empty &&
echo two > 'sub/two words' && ln -s ../note.txt sub/link && chmod 0640 note.txt && chown 1234:1234 empty
docker volume create m12-live >/dev/null && docker volume create m12-stop >/dev/null
head -c 1M /dev/urandom > `+m12VolumeDir("m12-live")+`/live.bin
head -c 128M /dev/urandom > `+m12VolumeDir("m12-stop")+`/stop.bin && echo keep > `+m12VolumeDir("m12-stop")+`/keep.txt`)
	for name, volume := range map[string]string{m12Live: "m12-live", m12Stopper: "m12-stop"} {
		r.root(t, "docker run -d --init --restart unless-stopped --name "+name+" -v "+volume+":/m12 --entrypoint sleep "+m12PGOld+" infinity")
	}
}

// plan creates a backup plan that keeps every snapshot the scenarios take.
func (r *m12Run) plan(t *testing.T, slug, repo, schedule string, src backups.Sources, excludes ...string) {
	t.Helper()
	zero := 0
	r.apply(t, "backups.plan.create", backups.PlanInput{Slug: slug, Repo: repo, Sources: src, Excludes: excludes,
		Schedule: schedule, RandomDelaySeconds: &zero, Retention: &backups.Retention{Last: 100}}, nil)
}

// files makes what the steps about the recovery kit and the runbook find on a
// host with backups: the plan m12-files and an upstream restic.
func (r *m12Run) files(t *testing.T) {
	r.sources(t)
	r.filesPlan(t, m12Never)
	r.upstreamRestic(t)
}

// filesPlan creates the plan m12-files with a path, a live volume and a
// stop-marked volume.
func (r *m12Run) filesPlan(t *testing.T, schedule string) {
	t.Helper()
	r.plan(t, "m12-files", r.s3, schedule, backups.Sources{Paths: []string{m12Files},
		Volumes: []backups.VolumeSource{{Name: "m12-live"}, {Name: "m12-stop", StopContainers: true}}})
}

// backupTimer: a plan with a path, a live volume and a stop-marked volume
// runs on its timer; only the last one's container is stopped for it.
func (r *m12Run) backupTimer(t *testing.T) {
	r.filesPlan(t, "minutely")
	rec := m12Succeeded(t, r.waitRun(t, "m12-files", 0, 6*time.Minute))
	r.apply(t, "backups.plan.disable", backups.SlugInput{Slug: "m12-files"}, nil)
	r.waitIdle(t, "m12-files", 3*time.Minute)
	m12Snapshot(t, rec, "files")
	m12Snapshot(t, rec, "volume")
	r.waitRunning(t, m12Stopper, true, time.Minute)

	begin, err := time.Parse(time.RFC3339, rec.Start)
	if err != nil {
		t.Fatal(err)
	}
	for name, stopped := range map[string]bool{m12Stopper: true, m12Live: false} {
		out, err := r.container(r.ctx, name, "{{.State.StartedAt}}")
		if err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339Nano, out)
		if err != nil {
			t.Fatal(err)
		}
		if at.After(begin) != stopped {
			t.Errorf("container %s started at %s and the run at %s, want it restarted by the run: %t", name, out, rec.Start, stopped)
		}
	}
}

// backupRestores: a copy and restores in place of files and of a volume are
// byte-identical; files the snapshot lacks stay, and go from a volume.
func (r *m12Run) backupRestores(t *testing.T) {
	rec := r.runNow(t, "m12-files", 10*time.Minute)
	files, volume := m12Snapshot(t, rec, "files"), m12Snapshot(t, rec, "volume")
	stopDir := m12VolumeDir("m12-stop")
	wantFiles, wantLive, wantStop := r.manifest(t, m12Files), r.manifest(t, m12VolumeDir("m12-live")), r.manifest(t, stopDir)

	var c backups.RestoredCopy
	r.apply(t, "backups.restore.copy", backups.RestoreCopyInput{Repo: r.s3, Snapshot: files}, &c)
	m12Same(t, "the copy of the files", r.manifest(t, c.Path+m12Files), wantFiles)
	m12Same(t, "the copy of the live volume", r.manifest(t, c.Path+m12VolumeDir("m12-live")), wantLive)
	var l backups.RestoreList
	r.read(t, "backups.restore.list", struct{}{}, &l)
	if !slices.ContainsFunc(l.Restores, func(x backups.RestoredCopy) bool { return x.ID == c.ID && x.Size > 0 }) {
		t.Errorf("backups.restore.list does not hold the copy %s with its size", c.ID)
	}

	r.root(t, "cd "+m12Files+" && echo changed > note.txt && rm random.bin && echo extra > extra.txt")
	r.stepUp(t)
	var in backups.RestoredInplace
	r.apply(t, "backups.restore.inplace", backups.RestoreInplaceInput{Repo: r.s3, Snapshot: files, Kind: "files", Paths: []string{m12Files}}, &in)
	if in.PreRestoreSnapshot == "" {
		t.Error("the restore of the files names no pre-restore snapshot")
	}
	if got := r.root(t, "cat "+m12Files+"/extra.txt && rm "+m12Files+"/extra.txt"); got != "extra" {
		t.Errorf("the file the snapshot lacks holds %q after the restore, want it untouched", got)
	}
	m12Same(t, "the files restored in place", r.manifest(t, m12Files), wantFiles)

	r.root(t, "cd "+stopDir+" && echo changed > keep.txt && echo extra > extra.txt")
	r.apply(t, "backups.restore.inplace", backups.RestoreInplaceInput{Repo: r.s3, Snapshot: volume, Kind: "volume"}, nil)
	m12Same(t, "the volume restored in place", r.manifest(t, stopDir), wantStop)
	r.waitRunning(t, m12Stopper, true, time.Minute)
}

func m12Same(t *testing.T, what, got, want string) {
	t.Helper()
	if want == "" || got != want {
		t.Errorf("%s:\n%s\nwant\n%s", what, got, want)
	}
}

// hold starts a run of plan, whose source is the stop-marked volume, and
// pauses the S3 server once the run has stopped the container, so restic
// waits. The run asks the server before that too, so it is not paused first.
func (r *m12Run) hold(t *testing.T, plan string) {
	t.Helper()
	r.waitRunning(t, m12Stopper, true, time.Minute)
	r.put(t, "/run/m12-hold.sh", "0600", []byte(`while [ "$(docker inspect -f '{{.State.Running}}' `+m12Stopper+`)" = true ]; do sleep 0.02; done
docker pause `+m12MinIO+"\n"))
	t.Cleanup(r.resumeS3)
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo systemctl stop m12-hold.service") })
	r.root(t, "systemd-run --quiet --collect --unit=m12-hold bash /run/m12-hold.sh")
	r.apply(t, "backups.plan.run", backups.SlugInput{Slug: plan}, nil)
	r.waitRunning(t, m12Stopper, false, 2*time.Minute)
	r.eventually(t, time.Minute, func(ctx context.Context) error {
		st, err := r.container(ctx, m12MinIO, "{{.State.Status}}")
		if err == nil && st != "paused" {
			err = fmt.Errorf("harness: the S3 server is %s, want it paused", st)
		}
		return err
	})
	r.eventually(t, time.Minute, func(ctx context.Context) error { return r.inUnit(ctx, m12BackupUnit(plan), "/restic") })
}

// backupAgentRestart: an agent restart ends neither a run, whose containers
// stay stopped until its snapshot ends, nor a restore, and both are recorded.
func (r *m12Run) backupAgentRestart(t *testing.T) {
	r.plan(t, "m12-held", r.s3, m12Never, backups.Sources{Volumes: []backups.VolumeSource{{Name: "m12-stop", StopContainers: true}}})
	n := r.countRuns(t, "m12-held")
	r.hold(t, "m12-held")
	r.restartAgent(t, m12BackupUnit("m12-held"))
	r.waitRunning(t, m12Stopper, false, 10*time.Second)
	r.resumeS3()
	rec := m12Succeeded(t, r.waitRun(t, "m12-held", n, 10*time.Minute))
	r.waitRunning(t, m12Stopper, true, time.Minute)

	// The restore starts while the test holds the backup lock, so the server
	// is paused before restic first asks it.
	r.root(t, "systemd-run --quiet --collect --unit=m12-lock flock "+m12BackupLock+" sleep 600")
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo systemctl stop m12-lock.service") })
	r.eventually(t, time.Minute, func(ctx context.Context) error {
		_, err := r.f.agent.Run(ctx, "! sudo flock -n "+m12BackupLock+" true")
		return err
	})
	id := r.start(t, "backups.restore.copy", backups.RestoreCopyInput{Repo: r.s3, Snapshot: m12Snapshot(t, rec, "volume")})
	r.pauseS3(t)
	r.root(t, "systemctl stop m12-lock.service")
	unit := m12TaskUnit(id)
	r.eventually(t, 2*time.Minute, func(ctx context.Context) error { return r.inUnit(ctx, unit, "/restic") })
	r.restartAgent(t, unit)
	r.resumeS3()
	var c backups.RestoredCopy
	r.completed(t, id, &c)
	dir := m12VolumeDir("m12-stop")
	m12Same(t, "the copy restored across an agent restart", r.manifest(t, c.Path+dir), r.manifest(t, dir))
}

// backupAgentStopped: a timer that fires while the agent is stopped runs its
// plan and records the run.
func (r *m12Run) backupAgentStopped(t *testing.T) {
	const plan = "m12-stopped"
	r.plan(t, plan, r.s3, "minutely", backups.Sources{Paths: []string{m12Files + "/note.txt"}})
	r.root(t, "systemctl stop "+update.AgentUnit)
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo systemctl start "+update.AgentUnit) })
	at := vmNow(r.ctx, t, r.f.agent)
	uptime := r.root(t, "cut -d. -f1 /proc/uptime")
	stopped, err := strconv.ParseInt(uptime, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	r.eventually(t, 5*time.Minute, func(ctx context.Context) error {
		unit := m12BackupUnit(plan)
		out, err := r.f.agent.Run(ctx, "systemctl show -p ExecMainStartTimestampMonotonic --value "+unit+
			" && systemctl show -p ExecMainExitTimestampMonotonic --value "+unit)
		if err != nil {
			return err
		}
		var begun, ended int64 // microseconds since boot
		if _, err := fmt.Sscan(out, &begun, &ended); err != nil {
			return fmt.Errorf("harness: when %s ran: %q: %w", unit, out, err)
		}
		if begun <= (stopped+1)*1_000_000 || ended < begun {
			return fmt.Errorf("harness: %s began at %d and ended at %d, want a whole run after %d s", unit, begun, ended, stopped)
		}
		return nil
	})
	r.root(t, "systemctl stop darkpanel-backup-"+plan+".timer")
	r.waitIdle(t, plan, 2*time.Minute)
	if st := unitState(r.ctx, r.f.agent, update.AgentUnit); st == "active" {
		t.Fatal("the agent runs again, so the timer did not fire without it")
	}
	back := vmNow(r.ctx, t, r.f.agent)
	r.root(t, "systemctl start "+update.AgentUnit)
	r.agentUp(t)
	r.apply(t, "backups.plan.disable", backups.SlugInput{Slug: plan}, nil)
	runs, err := r.runs(r.ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(runs, func(rec backups.RunRecord) bool {
		s, err := time.Parse(time.RFC3339, rec.Start)
		return err == nil && s.Unix() >= at && s.Unix() < back && rec.State == backups.RunSucceeded
	}) {
		t.Errorf("no succeeded run began between %d and %d, while the agent was stopped: %s", at, back, m3JSON(runs))
	}
}

// backupAgentUpdate: a run that holds no lock, since its container belongs to
// no Compose project, does not hold up an update of the agent, goes on beside
// it and is recorded.
func (r *m12Run) backupAgentUpdate(t *testing.T) {
	n := r.countRuns(t, "m12-held")
	r.hold(t, "m12-held")
	requireNoLocks(r.ctx, t, r.f.agent)
	r.outlives(t, m12BackupUnit("m12-held"), "the agent's update", func() {
		ro := followRollout(r.ctx, t, r.f, startRollout(r.ctx, t, r.f, versionGood).ID, pollInterval, nil)
		if ro.State != core.RolloutSucceeded {
			t.Fatalf("the rollout to %s ended %s, want %s: %s", versionGood, ro.State, core.RolloutSucceeded, m3JSON(ro))
		}
		requireFleetVersion(r.ctx, t, r.f, versionGood)
	})
	r.waitRunning(t, m12Stopper, false, 10*time.Second)
	r.resumeS3()
	m12Succeeded(t, r.waitRun(t, "m12-held", n, 10*time.Minute))
	r.waitRunning(t, m12Stopper, true, time.Minute)
}

// backupReboot: a reboot during a run leaves no stopped container, and the
// plan runs again afterwards.
func (r *m12Run) backupReboot(t *testing.T) {
	r.hold(t, "m12-held")
	if err := r.f.agent.Reboot(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.waitRunning(t, m12Stopper, true, 5*time.Minute)
	r.waitRunning(t, m12MinIO, true, 2*time.Minute)
	r.waitS3(t)
	r.agentUp(t)
	r.waitUsable(t, "backups")
	r.waitIdle(t, "m12-held", 3*time.Minute)
	r.runNow(t, "m12-held", 10*time.Minute)
	r.waitRunning(t, m12Stopper, true, time.Minute)
}

// backupKilled: a run killed while it holds the repository's lock leaves no
// stopped container, and the plan's next run succeeds. It has a repository
// of its own, so a lock left behind blocks no other scenario.
func (r *m12Run) backupKilled(t *testing.T) {
	const plan = "m12-killed"
	dest := r.s3Destination(t, "m12-s3-killed", "killed")
	r.repository(t, dest)
	r.plan(t, plan, dest, m12Never, backups.Sources{Volumes: []backups.VolumeSource{{Name: "m12-stop", StopContainers: true}}})
	unit := m12BackupUnit(plan)
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo systemctl kill --signal=KILL "+unit) })

	// The server stops answering as soon as the lock of the read of the volume
	// is in the bucket. While the container still runs, the run takes another
	// one for a moment, to wait until it has the repository.
	r.waitRunning(t, m12Stopper, true, time.Minute)
	t.Cleanup(r.resumeS3)
	locks := m12MinIOData + "/" + m12Bucket + "/killed/*/locks/*"
	r.put(t, "/run/m12-watch.sh", "0600", []byte(`while [ "$(docker inspect -f '{{.State.Running}}' `+m12Stopper+`)" = true ]; do sleep 0.02; done
until compgen -G '`+locks+`' >/dev/null; do sleep 0.02; done
docker pause `+m12MinIO+"\n"))
	r.root(t, "systemd-run --quiet --collect --unit=m12-watch bash /run/m12-watch.sh")
	r.apply(t, "backups.plan.run", backups.SlugInput{Slug: plan}, nil)
	r.eventually(t, 2*time.Minute, func(ctx context.Context) error {
		st, err := r.container(ctx, m12MinIO, "{{.State.Status}}")
		if err == nil && st != "paused" {
			err = fmt.Errorf("harness: the S3 server is %s, want it paused once restic holds its lock", st)
		}
		return err
	})
	if err := r.inUnit(r.ctx, unit, "/restic"); err != nil {
		t.Fatal(err)
	}
	r.waitRunning(t, m12Stopper, false, 10*time.Second)
	// systemd 255 has answered "Failed to send signal SIGKILL to auxiliary
	// processes: Invalid argument" for a run that did die; the container that
	// comes back is what shows it.
	if out, err := r.f.agent.Run(r.ctx, "sudo systemctl kill --signal=KILL "+unit); err != nil {
		t.Logf("systemctl kill: %v\n%s", err, out)
	}
	r.waitRunning(t, m12Stopper, true, 3*time.Minute)
	r.waitIdle(t, plan, time.Minute)
	if left := r.root(t, "ls "+backups.StateDir); strings.Contains(left, plan+".stopped") {
		t.Errorf("the killed run left its list of stopped containers: %s", left)
	}
	r.resumeS3()
	r.waitS3(t)
	r.runNow(t, plan, 5*time.Minute)
	r.waitRunning(t, m12Stopper, true, time.Minute)
}

// backupKit: upstream restic, without Darkpanel, lists and restores the
// snapshots of both repositories, one of a stop-marked volume too, with the
// recovery kit and the destination's credentials, or a key of one's own for
// the SFTP account.
func (r *m12Run) backupKit(t *testing.T) {
	r.plan(t, "m12-sftp", r.sftp, m12Never, backups.Sources{Paths: []string{m12Files}})
	rec := r.runNow(t, "m12-files", 10*time.Minute)
	// The snapshots taken at each destination, by the directory they hold.
	taken := map[string]map[string]string{
		r.s3:   {m12Files: m12Snapshot(t, rec, "files"), m12VolumeDir("m12-stop"): m12Snapshot(t, rec, "volume")},
		r.sftp: {m12Files: m12Snapshot(t, r.runNow(t, "m12-sftp", 10*time.Minute), "files")},
	}
	r.upstreamRestic(t)
	r.root(t, "ssh-keygen -q -t ed25519 -N '' -f /root/m12-own-key")
	r.authorize(t, "m12sftp", r.root(t, "cat /root/m12-own-key.pub"))
	for _, c := range []struct {
		dest, env, options string
		kit                controller.Kit
	}{
		{r.s3, "export AWS_ACCESS_KEY_ID=" + m3Quote(r.accessKey) + " AWS_SECRET_ACCESS_KEY=" + m3Quote(r.secretKey), "", r.s3Kit},
		{r.sftp, "", ` -o sftp.command="ssh -i /root/m12-own-key -o BatchMode=yes -o StrictHostKeyChecking=accept-new m12sftp@127.0.0.1 -s sftp"`, r.sftpKit},
	} {
		restic := "/root/restic --no-cache -r " + m3Quote(c.kit.Location) + c.options
		env := "set -eu\nexport RESTIC_PASSWORD=" + m3Quote(c.kit.Password) + "\n" + c.env + "\n"
		var listed []struct {
			ID string `json:"id"`
		}
		out := r.rootInput(t, "upstream restic snapshots", env+restic+" snapshots --json\n")
		if err := json.Unmarshal([]byte(out), &listed); err != nil {
			t.Fatal(err)
		}
		for dir, id := range taken[c.dest] {
			if !slices.ContainsFunc(listed, func(s struct {
				ID string `json:"id"`
			}) bool {
				return s.ID == id
			}) {
				t.Errorf("upstream restic lists %d snapshots of %s and not %s", len(listed), c.kit.Location, id)
			}
			target := "/root/m12-kit-" + id
			r.rootInput(t, "upstream restic restore", env+restic+" restore "+id+" --target "+target+" >/dev/null\n")
			m12Same(t, dir+" as upstream restic restored it from "+c.kit.Location, r.manifest(t, target+dir), r.manifest(t, dir))
		}
	}
}

// upstreamRestic puts the restic of its own project, checked against the pin, at
// /root/restic.
func (r *m12Run) upstreamRestic(t *testing.T) {
	t.Helper()
	pin := platform.ToolPins["restic"]
	asset := pin.Assets["amd64"]
	r.retry(t, "curl -fsSL --retry 3 -o /root/restic.bz2 "+pin.BaseURL+asset.Name)
	r.root(t, `python3 -c 'import bz2; open("/root/restic", "wb").write(bz2.open("/root/restic.bz2").read())' && chmod 0700 /root/restic`)
	if sum, _, _ := strings.Cut(r.root(t, "sha256sum /root/restic"), " "); sum != asset.BinarySHA256 {
		t.Fatalf("the upstream restic has SHA-256 %s, want the pinned %s", sum, asset.BinarySHA256)
	}
}

// backupLocked: a prune that was killed leaves its exclusive lock in the
// repository, which stops restic's own listing; the reads of snapshots answer.
func (r *m12Run) backupLocked(t *testing.T) {
	const unlock = "restic --no-cache unlock --remove-all >/dev/null\n"
	t.Cleanup(func() {
		if _, err := r.upstream(r.ctx, unlock); err != nil {
			t.Error(err)
		}
	})
	// A run that the reboot cut off may have left a lock of its own.
	locks := m12MinIOData + "/" + m12Bucket + "/fleet/*/locks/*"
	if _, err := r.upstream(r.ctx, unlock+"restic --no-cache prune >/dev/null 2>&1 &\n"+
		"until compgen -G '"+locks+"' >/dev/null; do kill -0 $!; sleep 0.02; done\nkill -KILL $!\nwait $! || true\n"); err != nil {
		t.Fatalf("kill a prune that has its lock: %v", err)
	}
	const refusal = "repository is already locked exclusively"
	if _, err := r.upstream(r.ctx, "restic --no-cache snapshots >/dev/null\n"); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("restic snapshots after the prune was killed: %v, want %q", err, refusal)
	}

	listed := r.snapshots(t)
	i := slices.IndexFunc(listed, func(s backups.Snapshot) bool { return s.Plan == "m12-files" && s.Kind == "files" })
	if i < 0 {
		t.Fatalf("the locked repository lists %d snapshots, and none of the files of m12-files", len(listed))
	}
	var ls backups.SnapshotLs
	r.read(t, "backups.snapshot.ls", backups.SnapshotLsInput{Repo: r.s3, Snapshot: listed[i].ID, Path: m12Files}, &ls)
	if !slices.ContainsFunc(ls.Entries, func(e backups.SnapshotEntry) bool { return e.Name == "note.txt" && e.Type == "file" }) {
		t.Errorf("snapshot %s of the locked repository lists %s in %s, want note.txt too", listed[i].ID, m3JSON(ls.Entries), m12Files)
	}
}

// backupRoot: a plan with source / holds nothing at or below the refused
// roots. The excludes only keep the run short.
func (r *m12Run) backupRoot(t *testing.T) {
	const plan = "m12-root"
	r.root(t, "ls -d "+strings.Join(append(slices.Clone(backups.RefusedRoots), backups.CacheDir, backups.RestoresDir), " "))
	r.plan(t, plan, r.s3, m12Never, backups.Sources{Paths: []string{"/"}}, "/usr", "/boot", "/snap", "/var/lib/docker",
		"/var/lib/containerd", "/var/lib/snapd", "/var/lib/apt", "/var/cache/apt", "/var/cache/harness-packages", m12MinIOData, "/home/m12sftp", "/root", m12Dir)
	r.apply(t, "backups.plan.run", backups.SlugInput{Slug: plan}, nil)
	rec := r.waitRun(t, plan, 0, 10*time.Minute)
	// A live root has files that vanish while restic reads them, which makes
	// the run partial and leaves its snapshot.
	if rec.State != backups.RunSucceeded && rec.State != backups.RunPartial {
		t.Fatalf("the run of / ended %s: %s", rec.State, m3JSON(rec))
	}
	out, err := r.upstream(r.ctx, "restic --no-cache -q ls "+m12Snapshot(t, rec, "files")+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains("\n"+out, "\n/etc/hostname\n") {
		t.Fatalf("the snapshot of / lists %d bytes of paths without /etc/hostname", len(out))
	}
	if got := m12xRefused(out); len(got) > 0 {
		t.Errorf("the snapshot of / holds %d refused paths, such as %q", len(got), got[:min(len(got), 10)])
	}
}

// backupReads: every recorded run has a next due time after its start, the
// repository's size and count were read from real restic output, and a
// schedule's next three runs come in order.
func (r *m12Run) backupReads(t *testing.T) {
	runs, err := r.runs(r.ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) < 5 {
		t.Errorf("%d recorded runs, want those of every scenario", len(runs))
	}
	for _, rec := range runs {
		if err := m12xNextDue(rec); err != nil {
			t.Error(err)
		}
	}
	var l backups.RepoList
	r.read(t, "backups.repo.list", struct{}{}, &l)
	for _, id := range []string{r.s3, r.sftp} {
		i := slices.IndexFunc(l.Repos, func(e backups.RepoListEntry) bool { return e.Destination == id })
		if i < 0 {
			t.Errorf("backups.repo.list lacks the repository at %s", id)
		} else if e := l.Repos[i]; e.Size <= 0 || e.Snapshots <= 0 {
			t.Errorf("the repository at %s has size %d and %d snapshots, want both above zero", e.DestinationName, e.Size, e.Snapshots)
		}
	}
	var next jobs.ScheduleCheck
	r.read(t, "backups.schedule.check", jobs.ScheduleInput{Schedule: "*-*-* 03:30:00"}, &next)
	if len(next.Next) != 3 || !slices.IsSorted(next.Next) || next.Next[0] == next.Next[2] {
		t.Errorf("backups.schedule.check gives %v, want three times in order", next.Next)
	}
}

// The instances of the databases scenarios. appxdb is the name app_db would
// also match if a MySQL grant left its underscore a wildcard.
var (
	m12PG   = m12DB{name: "m12-pg", engine: databases.EnginePostgres, major: "17", client: m12PGOld, port: 15432}
	m12My84 = m12DB{name: "m12-my84", engine: databases.EngineMySQL, major: "8.4", client: m12MySQL84, port: 13306}
	m12My97 = m12DB{name: "m12-my97", engine: databases.EngineMySQL, major: "9.7", client: m12MySQL97}
)

const (
	m12AppDB   = "app_db"
	m12OtherDB = "appxdb"
	m12Owner   = "app_owner"
	m12Other   = "other_owner"
	m12Reader  = "reader"
	m12Items   = "SELECT id, v FROM items ORDER BY id;"
)

// m12Users are an instance's sign-ins: the owner of app_db, a read-only user
// of it, and the owner of appxdb.
type m12Users struct {
	owner, reader, other m12Login
	items                string // what m12Items prints at first
}

func (r *m12Run) databases(t *testing.T) {
	if r.s3 == "" {
		t.Fatal("the setup made no repository")
	}
	users := r.allInstances(t)
	if users == nil {
		return
	}
	pg, my, my97 := users[m12PG.name], users[m12My84.name], users[m12My97.name]
	m12Steps(t, []m12Step{
		{"network", false, func(t *testing.T) { r.dbNetwork(t, pg) }},
		{"drops", false, r.dbDrops},
		{"dumps", true, r.dbDumps},
		{"kit-after-dump", false, r.kitAfterDump},
		{"runbook", false, func(t *testing.T) { r.runbook(t, users) }},
		{"restore-postgres", false, func(t *testing.T) { r.dbRestore(t, m12PG, pg) }},
		{"restore-mysql", false, func(t *testing.T) { r.dbRestore(t, m12My84, my) }},
		{"restore-mysql97", false, func(t *testing.T) { r.dbRestore(t, m12My97, my97) }},
		{"new-instance-postgres", false, func(t *testing.T) { r.dbNewPostgres(t, pg) }},
		{"new-instance-mysql", false, func(t *testing.T) { r.dbNewInstance(t, my) }},
		{"update", false, func(t *testing.T) { r.dbUpdate(t, pg) }},
		{"owner", false, r.dbOwner},
		{"user-rights", false, r.dbUserRights},
		{"user-definer", false, func(t *testing.T) { r.dbUserDefiner(t, my97) }},
	})
}

// allInstances makes the instances of the scenarios with their users, nil when
// one failed.
func (r *m12Run) allInstances(t *testing.T) map[string]*m12Users {
	users := map[string]*m12Users{}
	for _, d := range []m12DB{m12PG, m12My84, m12My97} {
		if !t.Run("instance-"+d.name, func(t *testing.T) {
			users[d.name] = r.instance(t, d)
			r.access(t, d, users[d.name])
		}) {
			return nil
		}
	}
	r.pg = users[m12PG.name]
	return users
}

// instances makes what the uninstall finds of the databases: every instance with
// its dumps, containers on their network, one that was restored in place, and
// PostgreSQL on its newest image.
func (r *m12Run) instances(t *testing.T) {
	if r.s3 == "" {
		t.Fatal("the setup made no repository")
	}
	if r.allInstances(t) == nil {
		return
	}
	r.dbNetwork(t, r.pg)
	r.dbDumps(t)
	r.restoreDB(t, m12PG, "database", m12PG.name+"/"+m12AppDB, "")
	r.dbUpdate(t, r.pg)
}

// instance creates d with database app_db, and requires it healthy on the
// shared network and published on 127.0.0.1 alone, or not at all.
func (r *m12Run) instance(t *testing.T, d m12DB) *m12Users {
	t.Helper()
	ch := r.apply(t, "databases.instance.create", databases.CreateInput{Name: d.name, Engine: d.engine, Major: d.major,
		Database: m12AppDB, Owner: m12Owner, LoopbackPort: d.port}, nil)
	var made databases.CreateOutput
	r.take(t, ch.ID, &made)
	if made.Password == "" || !strings.HasSuffix(made.ConnectionString, "@"+d.container()+":"+strconv.Itoa(d.enginePort())+"/"+m12AppDB) ||
		!strings.Contains(made.ConnectionString, m12Owner+":"+made.Password+"@") {
		t.Errorf("the create of %s does not give a password and a connection string that names it, %s and %s", d.name, d.container(), m12AppDB)
	}
	var l databases.InstanceList
	r.read(t, "databases.instance.list", struct{}{}, &l)
	i := slices.IndexFunc(l.Instances, func(v databases.InstanceView) bool { return v.Name == d.name })
	if i < 0 {
		t.Fatalf("databases.instance.list lacks %s", d.name)
	}
	if v := l.Instances[i]; v.State != "running" || v.Health != "healthy" || v.DataBytes == nil || *v.DataBytes <= 0 {
		t.Errorf("instance %s is listed as %s", d.name, m3JSON(v))
	}
	nets, err := r.container(r.ctx, d.container(), "{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}")
	if err != nil || nets != "darkpanel-data" {
		t.Errorf("%s is on networks %q (%v), want darkpanel-data alone", d.container(), nets, err)
	}
	want := ""
	if d.port != 0 {
		want = "127.0.0.1:" + strconv.Itoa(d.port)
	}
	if got := r.root(t, "docker port "+d.container()+" | sed 's/.* -> //'"); got != want {
		t.Errorf("%s is published on %q, want %q", d.container(), got, want)
	}
	if d.port != 0 {
		if got := r.root(t, "ss -Hltn 'sport = :"+strconv.Itoa(d.port)+"' | awk '{print $4}'"); got != want {
			t.Errorf("the host listens for %s on %q, want %q", d.name, got, want)
		}
	}
	return &m12Users{owner: m12Login{m12Owner, made.Password, m12AppDB}}
}

// user creates user with access to db and returns its sign-in.
func (r *m12Run) user(t *testing.T, d m12DB, user, db, access string) m12Login {
	t.Helper()
	r.stepUp(t)
	ch := r.apply(t, "databases.user.create", databases.UserCreateInput{Name: d.name, User: user, Database: db, Access: access}, nil)
	var s databases.UserSecret
	r.take(t, ch.ID, &s)
	return m12Login{user, s.Password, db}
}

// access: the owner writes, a read-only user only reads, neither owner
// reaches the other's database, and a reset ends the old password.
func (r *m12Run) access(t *testing.T, d m12DB, u *m12Users) {
	t.Helper()
	r.must(t, d, u.owner, "CREATE TABLE items (id int PRIMARY KEY, v varchar(40)); INSERT INTO items VALUES (1, 'one'), (2, 'two');")
	u.items = r.must(t, d, u.owner, m12Items)
	if len(strings.Split(u.items, "\n")) != 2 {
		t.Fatalf("the owner of %s reads %q, want two rows", d.name, u.items)
	}
	if d.port != 0 {
		if got, err := r.loopback(r.ctx, d, u.owner, m12Items); err != nil || got != u.items {
			t.Errorf("%s on 127.0.0.1:%d reads %q, %v", d.name, d.port, got, err)
		}
	}
	u.reader = r.user(t, d, m12Reader, m12AppDB, databases.AccessReadOnly)
	m12Same(t, "what the read-only user of "+d.name+" reads", r.must(t, d, u.reader, m12Items), u.items)
	r.denied(t, d, u.reader, "INSERT INTO items VALUES (3, 'three');", m12NoWrite)

	r.apply(t, "databases.database.create", databases.DatabaseInput{Name: d.name, Database: m12OtherDB}, nil)
	u.other = r.user(t, d, m12Other, m12OtherDB, databases.AccessOwner)
	r.must(t, d, u.other, "CREATE TABLE own (id int);")
	r.denied(t, d, m12Login{m12Other, u.other.password, m12AppDB}, "SELECT 1;", m12NoDatabase)
	r.denied(t, d, m12Login{m12Owner, u.owner.password, m12OtherDB}, "SELECT 1;", m12NoDatabase)

	r.stepUp(t)
	ch := r.apply(t, "databases.user.reset-password", databases.UserInput{Name: d.name, User: m12Reader}, nil)
	var s databases.UserSecret
	r.take(t, ch.ID, &s)
	r.denied(t, d, u.reader, "SELECT 1;", m12BadPassword)
	u.reader.password = s.Password
	m12Same(t, "what the read-only user of "+d.name+" reads with the new password", r.must(t, d, u.reader, m12Items), u.items)
}

// dbNetwork: a standalone container, a discovered Compose project and an
// untrusted stack join darkpanel-data through Darkpanel and reach the
// instance; the network itself cannot be removed.
func (r *m12Run) dbNetwork(t *testing.T, u *m12Users) {
	const network = "darkpanel-data"
	reaches := func(t *testing.T, container string) {
		t.Helper()
		r.waitRunning(t, container, true, time.Minute)
		got, err := r.from(r.ctx, container, m12PG, u.owner, m12Items)
		if err != nil || got != u.items {
			t.Errorf("%s reads %q from %s, %v; want %q", container, got, m12PG.container(), err, u.items)
		}
	}
	file := func(networks string) string {
		return "services:\n  app:\n    image: " + m12PGOld + "\n    entrypoint: [sleep, infinity]\n    init: true\n" + networks
	}
	joined := file("    networks: [" + network + "]\nnetworks:\n  " + network + ":\n    external: true\n")

	t.Run("container", func(t *testing.T) {
		r.root(t, "docker run -d --init --name m12-alone --entrypoint sleep "+m12PGOld+" infinity")
		if _, err := r.from(r.ctx, "m12-alone", m12PG, u.owner, "SELECT 1;"); err == nil {
			t.Error("the container reaches the instance before it is on the network")
		}
		r.apply(t, "docker.network.connect", docker.ConnectInput{Network: network, Container: "m12-alone"}, nil)
		reaches(t, "m12-alone")
	})
	t.Run("project", func(t *testing.T) {
		const name = "m12-project"
		dir := m12Dir + "/" + name
		m4cWrite(r.ctx, t, r.f.agent, dir+"/compose.yaml", file(""))
		r.root(t, "docker compose --project-directory "+dir+" -p "+name+" -f "+dir+"/compose.yaml up -d 2>/dev/null")
		m4cWaitProject(r.ctx, t, r.f, name, func(p docker.Project) error {
			if p.Running != 1 {
				return fmt.Errorf("harness: %d containers of %s run, want 1", p.Running, name)
			}
			return nil
		})
		m4cWrite(r.ctx, t, r.f.agent, dir+"/compose.yaml", joined)
		r.apply(t, "docker.compose.up", docker.ComposeInput{Project: name}, nil)
		reaches(t, name+"-app-1")
	})
	t.Run("stack", func(t *testing.T) {
		const name = "m12-stack"
		r.commit(t, "app", joined)
		r.stack(t, "app", stacks.CreateInput{Name: name})
		f := r.fetch(t, name)
		if f.Head == "" {
			t.Fatalf("the fetch of %s found no commit: %s", name, f.Result)
		}
		r.deploy(t, name, f.Head)
		reaches(t, name+"-app-1")
	})
	_, err := m4Plan(r.ctx, r.f.api, r.f.agentID, "docker.network.remove", docker.NetworkInput{Network: network})
	if err := m11xRefused(err, string(errcode.DockerOwned)); err != nil {
		t.Errorf("removing %s: %v", network, err)
	}
}

// dbDrops: a dropped database and a dropped user are gone from each engine
// with the grants that tied them, and the user signs in no more.
func (r *m12Run) dbDrops(t *testing.T) {
	const db, user = "old_db", "old_reader"
	for _, d := range []m12DB{m12PG, m12My84, m12My97} {
		t.Run(d.name, func(t *testing.T) {
			r.apply(t, "databases.database.create", databases.DatabaseInput{Name: d.name, Database: db}, nil)
			old := r.user(t, d, user, db, databases.AccessReadOnly)
			r.must(t, d, old, "SELECT 1;")
			dropUser := func() { r.apply(t, "databases.user.drop", databases.UserInput{Name: d.name, User: user}, nil) }
			dropDB := func() {
				r.apply(t, "databases.database.drop", databases.DatabaseInput{Name: d.name, Database: db}, nil)
			}
			// The one that goes first takes the grants back: PostgreSQL
			// refuses to drop a user that has any, and MySQL keeps those on a
			// dropped database for the next one of its name.
			if d.engine == databases.EngineMySQL {
				dropDB()
				r.denied(t, d, old, "SELECT 1;", m12NoDatabase)
				dropUser()
			} else {
				dropUser()
				dropDB()
			}
			r.denied(t, d, old, "SELECT 1;", m12BadPassword)
			var left databases.InstanceDetail
			r.read(t, "databases.instance.get", databases.NameInput{Name: d.name}, &left)
			if slices.ContainsFunc(left.Databases, func(v databases.DatabaseView) bool { return v.Name == db }) ||
				slices.ContainsFunc(left.Users, func(v databases.UserView) bool { return v.Name == user }) || len(left.Users) < 3 {
				t.Errorf("after the drops %s holds %s, want neither %s nor %s and the others", d.name, m3JSON(left), db, user)
			}
		})
	}
}

// commit commits compose as compose.yaml, after running edits in the work
// tree, to branch main of m12git's bare repository name, which it makes when
// missing, and returns the commit.
func (r *m12Run) commit(t *testing.T, name, compose string, edits ...string) string {
	t.Helper()
	bare, work := "/home/m12git/"+name+".git", m12Dir+"/work-"+name
	r.root(t, "[ -d "+work+" ] || { git init -q -b main "+work+" && git init -q --bare -b main "+bare+"; }")
	m4cWrite(r.ctx, t, r.f.agent, work+"/compose.yaml", compose)
	// git refuses a repository of another user, so root owns it for the push.
	return r.root(t, "chown -R root: "+bare+" && cd "+work+" && "+strings.Join(append(edits, "git add -A"), " && ")+
		" && git -c user.name=m12 -c user.email=m12@example.com commit -q -m update && git push -q "+bare+" main && chown -R m12git: "+bare+
		" && git rev-parse HEAD")
}

// dbDumps runs a plan of every instance twice, keeping one dump of each: the
// first run's are forgotten by a real restic and the second's stay on offer.
func (r *m12Run) dbDumps(t *testing.T) {
	zero := 0
	in := backups.PlanInput{Slug: "m12-db", Repo: r.s3, Schedule: m12Never, RandomDelaySeconds: &zero, Retention: &backups.Retention{Last: 1},
		Sources: backups.Sources{Instances: []string{m12PG.name, m12My84.name, m12My97.name}}}
	r.apply(t, "backups.plan.create", in, nil)
	first := r.runNow(t, in.Slug, 10*time.Minute)
	second := r.runNow(t, in.Slug, 10*time.Minute)
	listed := r.dbSnapshots(t)
	for _, s := range first.Snapshots {
		if slices.ContainsFunc(listed, func(l backups.Snapshot) bool { return l.ID == s.ID }) {
			t.Errorf("the first dump of %s is still listed with keep last 1", s.Source)
		}
	}
	for _, s := range second.Snapshots {
		if !slices.ContainsFunc(listed, func(l backups.Snapshot) bool { return l.ID == s.ID && !l.Unconfirmed }) {
			t.Errorf("the dump of %s is not offered after the forget", s.Source)
		}
	}
	for _, d := range []m12DB{m12PG, m12My84, m12My97} {
		for _, source := range []string{d.name + "/" + m12AppDB, d.name + "/" + m12OtherDB, d.name + " globals"} {
			r.dump(t, source)
		}
	}
}

// kitAfterDump: the recovery kit's own command gives the files back although
// the repository's newest snapshot is a database dump, and its newest one of
// files is what a restore in place overwrote.
func (r *m12Run) kitAfterDump(t *testing.T) {
	files := m12Snapshot(t, r.runNow(t, "m12-files", 10*time.Minute), "files")
	want := r.manifest(t, m12Files)
	r.root(t, "echo damaged > "+m12Files+"/note.txt")
	r.stepUp(t)
	r.apply(t, "backups.restore.inplace", backups.RestoreInplaceInput{Repo: r.s3, Snapshot: files, Kind: "files", Paths: []string{m12Files}}, nil)
	m12Same(t, "the files restored in place before the kit's command", r.manifest(t, m12Files), want)
	r.runNow(t, "m12-db", 10*time.Minute)
	if strings.Count(r.s3Kit.RestoreCommand, "'<password>'") != 1 {
		t.Fatalf("the kit's command has no place for the password: %s", r.s3Kit.RestoreCommand)
	}
	r.root(t, "rm -rf /restore")
	r.rootInput(t, "the recovery kit's command", "set -eu\nexport PATH=/root:$PATH AWS_ACCESS_KEY_ID="+m3Quote(r.accessKey)+
		" AWS_SECRET_ACCESS_KEY="+m3Quote(r.secretKey)+"\n"+strings.Replace(r.s3Kit.RestoreCommand, "<password>", r.s3Kit.Password, 1)+" >/dev/null\n")
	m12Same(t, "the files the kit's command restored", r.manifest(t, "/restore"+m12Files), want)
	r.root(t, "rm -rf /restore")
}

// runbook: without Darkpanel, a dump of each engine loads into a server of
// one's own.
func (r *m12Run) runbook(t *testing.T, users map[string]*m12Users) {
	engines := []m12DB{m12PG, m12My84}
	password := rand.Text()
	r.put(t, "/root/m12-own.env", "0600", []byte("POSTGRES_PASSWORD="+password+"\nMYSQL_ROOT_PASSWORD="+password+"\n"))
	for _, d := range engines {
		t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo docker rm -f -v "+m12Own(d)) })
		r.root(t, "docker run -d --name "+m12Own(d)+" --hostname "+m12Own(d)+" --env-file /root/m12-own.env "+d.client)
	}
	for _, d := range engines {
		t.Run(d.engine, func(t *testing.T) { r.runbookLoad(t, d, users[d.name], password) })
	}
}

// m12Own names the server of d's engine that is no managed instance.
func m12Own(d m12DB) string { return "m12-own-" + d.engine }

// runbookLoad restores the dump of a database of d and its instance's users,
// and loads them into m12Own, all with the commands of docs/runbook.md, typed
// as they stand there. The owner signs in there with the password it had.
func (r *m12Run) runbookLoad(t *testing.T, d m12DB, u *m12Users, password string) {
	script := "set -eu\nexport PATH=/root:$PATH\n" + m12Runbook(t, "export RESTIC_PASSWORD=",
		"<password>", r.s3Kit.Password, "<key-id>", r.accessKey, "<secret-key>", r.secretKey)
	for _, source := range []string{d.name + "/" + m12AppDB, d.name + " globals"} {
		script += m12Runbook(t, "restore <snapshot-id>", "<location>", r.s3Kit.Location, "<snapshot-id>", r.dump(t, source))
	}
	r.root(t, "rm -rf /restore")
	r.rootInput(t, "the runbook's restore of the dumps", script)
	r.root(t, "docker cp /restore "+m12Own(d)+":/ && rm -rf /restore")

	// Until its first start is done, a server answers on its socket alone.
	ready, load := "pg_isready -q -h 127.0.0.1", "pg_restore "
	if d.engine == databases.EngineMySQL {
		ready, load = "mysqladmin ping --silent -h 127.0.0.1", "mysql "
	}
	r.eventually(t, 3*time.Minute, func(ctx context.Context) error {
		_, err := r.f.agent.Run(ctx, "sudo docker exec "+m12Own(d)+" "+ready)
		return err
	})
	r.typed(t, m12Own(d), password, m12Runbook(t, load, "<instance>", d.name, "<database>", m12AppDB))
	got, err := r.client(r.ctx, "exec -i "+m12Own(d)+" sh", d.script(), u.owner, m12Items,
		m12Own(d), strconv.Itoa(d.enginePort()), u.owner.user, u.owner.db)
	if err != nil || got != u.items {
		t.Errorf("the owner reads %q from the loaded dump of %s, %v; want %q", got, d.name, err, u.items)
	}
}

// dbSnapshots are the dumps of m12-db that the host's repository offers.
func (r *m12Run) dbSnapshots(t *testing.T) []backups.Snapshot {
	t.Helper()
	return slices.DeleteFunc(r.snapshots(t), func(s backups.Snapshot) bool { return s.Plan != "m12-db" })
}

// dump is the id of the one offered dump of source.
func (r *m12Run) dump(t *testing.T, source string) string {
	t.Helper()
	var ids []string
	for _, s := range r.dbSnapshots(t) {
		if s.Source == source {
			ids = append(ids, s.ID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("%d dumps of %s are offered, want 1", len(ids), source)
	}
	return ids[0]
}

// restoreDB restores the dump of source in place, or into newName.
func (r *m12Run) restoreDB(t *testing.T, d m12DB, kind, source, newName string) {
	t.Helper()
	r.stepUp(t)
	var out backups.RestoredInplace
	r.apply(t, "backups.restore.inplace", backups.RestoreInplaceInput{Repo: r.s3, Snapshot: r.dump(t, source), Kind: kind, NewName: newName}, &out)
	if pre := out.PreRestoreSnapshot != ""; pre != (newName == "") {
		t.Errorf("the restore of %s into %q on %s names a pre-restore snapshot: %t", source, newName, d.name, pre)
	}
}

// dbRestore: a dropped table comes back in place, also for the users made
// since the dump, and a restore into a new name leaves the original database
// as it is.
func (r *m12Run) dbRestore(t *testing.T, d m12DB, u *m12Users) {
	source := d.name + "/" + m12AppDB
	lateOwner := r.user(t, d, "late_owner", m12AppDB, databases.AccessOwner)
	lateReader := r.user(t, d, "late_reader", m12AppDB, databases.AccessReadOnly)
	r.must(t, d, lateOwner, "UPDATE items SET v = 'late';")
	for _, before := range []string{"UPDATE items SET v = 'lost';", "DROP TABLE items;"} {
		r.must(t, d, u.owner, before)
		r.restoreDB(t, d, "database", source, "")
		m12Same(t, "the table restored in place in "+d.name, r.must(t, d, u.owner, m12Items), u.items)
		for _, l := range []m12Login{u.reader, lateReader, lateOwner} {
			m12Same(t, "what "+l.user+" reads after it", r.must(t, d, l, m12Items), u.items)
		}
		r.must(t, d, lateOwner, "INSERT INTO items VALUES (3, 'three'); DELETE FROM items WHERE id = 3;")
		r.denied(t, d, lateReader, "INSERT INTO items VALUES (4, 'four');", m12NoWrite)
	}

	r.must(t, d, u.owner, "UPDATE items SET v = 'changed';")
	changed := r.must(t, d, u.owner, m12Items)
	r.restoreDB(t, d, "database", source, "app_copy")
	m12Same(t, "the table in the new database of "+d.name, r.super(t, d, "app_copy", m12Items), u.items)
	m12Same(t, "the original after a restore into a new name", r.must(t, d, u.owner, m12Items), changed)
}

// dbNewInstance: a MySQL instance made anew and restored from the dumps of
// the removed one has its users, their passwords and their grants.
func (r *m12Run) dbNewInstance(t *testing.T, u *m12Users) {
	d := m12My84
	r.apply(t, "databases.instance.remove", databases.RemoveInput{Name: d.name, DeleteVolume: true}, nil)
	r.apply(t, "databases.instance.create", databases.CreateInput{Name: d.name, Engine: d.engine, Major: d.major,
		Database: m12AppDB, Owner: "fresh_owner", LoopbackPort: d.port}, nil)
	r.denied(t, d, u.owner, "SELECT 1;", m12BadPassword)
	r.restoreDB(t, d, "database", d.name+"/"+m12AppDB, "")
	r.restoreDB(t, d, "globals", d.name+" globals", "")
	m12Same(t, "what the owner reads in the new instance", r.must(t, d, u.owner, m12Items), u.items)
	r.must(t, d, u.owner, "INSERT INTO items VALUES (3, 'three');")
	r.must(t, d, u.reader, m12Items)
	r.denied(t, d, u.reader, "INSERT INTO items VALUES (4, 'four');", m12NoWrite)
	r.denied(t, d, m12Login{m12Other, u.other.password, m12AppDB}, "SELECT 1;", m12NoDatabase)
	if got := r.super(t, d, "mysql", "SELECT CURRENT_USER();"); got != "root@localhost" {
		t.Errorf("the superuser signs in as %q after the globals restore", got)
	}
	if got := r.super(t, d, "mysql", "SELECT host FROM user WHERE user = 'root';"); got != "localhost" {
		t.Errorf("the superuser has accounts for the hosts %q, want localhost alone", got)
	}
	r.denied(t, d, r.superuser(t, d, "mysql"), "SELECT 1;", m12BadPassword)
}

// dbNewPostgres: a PostgreSQL instance made anew has another superuser
// password than the dumps of the removed one. It keeps that password through
// a restore of their roles, and the owner signs in with the one it had. A
// database of the instance opens only to the users it was granted there: the
// plan names the others who could open the dumped one, and the grant that it
// speaks of lets them in.
func (r *m12Run) dbNewPostgres(t *testing.T, u *m12Users) {
	d := m12PG
	was := r.superuser(t, d, "postgres").password
	r.apply(t, "databases.instance.remove", databases.RemoveInput{Name: d.name, DeleteVolume: true}, nil)
	r.apply(t, "databases.instance.create", databases.CreateInput{Name: d.name, Engine: d.engine, Major: d.major,
		Database: m12AppDB, Owner: m12Owner, LoopbackPort: d.port}, nil)
	if r.superuser(t, d, "postgres").password == was {
		t.Fatal("the new instance has the superuser password of the removed one, so a restore of its roles shows nothing")
	}
	r.denied(t, d, u.owner, "SELECT 1;", m12BadPassword)
	r.restoreDB(t, d, "globals", d.name+" globals", "")
	if got := r.super(t, d, "postgres", "SELECT current_user;"); got != "postgres" {
		t.Errorf("the superuser signs in as %q after the globals restore", got)
	}
	r.stepUp(t)
	p, err := m4Plan(r.ctx, r.f.api, r.f.agentID, "backups.restore.inplace",
		backups.RestoreInplaceInput{Repo: r.s3, Snapshot: r.dump(t, d.name+"/"+m12AppDB), Kind: "database"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(p.Diff, func(l core.DiffLine) bool {
		who, rest, _ := strings.Cut(l.Text, " could open the database that was dumped and may not open database "+m12AppDB+" now")
		return slices.Contains(strings.FieldsFunc(who, func(c rune) bool { return c == ',' || c == ' ' }), m12Reader) && strings.Contains(rest, "GRANT CONNECT")
	}) {
		t.Errorf("the plan does not name %s as a user whom database %s does not let in: %s", m12Reader, m12AppDB, m3JSON(p.Diff))
	}
	r.restoreDB(t, d, "database", d.name+"/"+m12AppDB, "")
	m12Same(t, "what the owner reads in the new instance", r.must(t, d, u.owner, m12Items), u.items)
	r.denied(t, d, u.reader, "SELECT 1;", m12NoDatabase)
	r.super(t, d, "postgres", "GRANT CONNECT ON DATABASE "+m12AppDB+" TO "+m12Reader+";")
	m12Same(t, "what the read-only user reads once it is let in", r.must(t, d, u.reader, m12Items), u.items)
}

// dbUpdate: the agent restarts while an update pulls the instance's image;
// the update completes, on another image and with the data it had.
func (r *m12Run) dbUpdate(t *testing.T, u *m12Users) {
	want := r.must(t, m12PG, u.owner, m12Items)
	var out databases.Updated
	r.acrossRestart(t, "databases.instance.update", databases.UpdateInput{Name: m12PG.name}, &out)
	if out.From == "" || out.From == out.To {
		t.Errorf("the update went from image %q to %q, want another one", out.From, out.To)
	}
	if got, err := r.container(r.ctx, m12PG.container(), "{{.Image}}"); err != nil || got != out.To {
		t.Errorf("%s runs image %q (%v), want %q", m12PG.container(), got, err, out.To)
	}
	m12Same(t, "the table after the update", r.must(t, m12PG, u.owner, m12Items), want)
}

// dbUserRights: PostgreSQL drops no user that has a right given by hand. The
// drop of one is refused while the user still has all its access, and goes
// through once that right was taken back.
func (r *m12Run) dbUserRights(t *testing.T) {
	const user = "by_hand"
	l := r.user(t, m12PG, user, m12AppDB, databases.AccessReadOnly)
	drop := databases.UserInput{Name: m12PG.name, User: user}
	for _, c := range []struct{ give, take string }{
		{"CREATE FUNCTION one() RETURNS int LANGUAGE sql AS 'SELECT 1'; GRANT EXECUTE ON FUNCTION one() TO " + user + ";", "DROP FUNCTION one();"},
		{"CREATE SCHEMA extra; GRANT USAGE ON SCHEMA extra TO " + user + ";", "DROP SCHEMA extra;"},
	} {
		r.super(t, m12PG, m12AppDB, c.give)
		_, err := m4Plan(r.ctx, r.f.api, r.f.agentID, "databases.user.drop", drop)
		if err := m11xRefused(err, string(errcode.DatabasesUserHasRights)); err != nil {
			t.Errorf("the drop of a user after %q: %v", c.give, err)
		}
		r.must(t, m12PG, l, m12Items)
		r.super(t, m12PG, m12AppDB, c.take)
	}
	r.super(t, m12PG, m12AppDB, "GRANT INSERT ON items TO "+user+";")
	r.apply(t, "databases.user.drop", drop, nil)
	r.denied(t, m12PG, l, "SELECT 1;", m12BadPassword)
}

// dbUserDefiner: a MySQL view runs with the rights of the user who made it,
// so the drop of that user is refused while it would break the view for
// everybody.
func (r *m12Run) dbUserDefiner(t *testing.T, u *m12Users) {
	const user, view = "view_maker", "SELECT id FROM recent ORDER BY id;"
	l := r.user(t, m12My97, user, m12AppDB, databases.AccessOwner)
	r.must(t, m12My97, l, "CREATE VIEW recent AS SELECT id FROM items;")
	want := r.must(t, m12My97, u.reader, view)
	drop := databases.UserInput{Name: m12My97.name, User: user}
	_, err := m4Plan(r.ctx, r.f.api, r.f.agentID, "databases.user.drop", drop)
	if err := m11xRefused(err, string(errcode.DatabasesUserOwnsObjects)); err != nil {
		t.Errorf("the drop of a user with whose rights a view runs: %v", err)
	}
	m12Same(t, "the view after the refused drop", r.must(t, m12My97, u.reader, view), want)
	r.must(t, m12My97, u.owner, "DROP VIEW recent;")
	r.apply(t, "databases.user.drop", drop, nil)
	r.denied(t, m12My97, l, "SELECT 1;", m12BadPassword)
}
