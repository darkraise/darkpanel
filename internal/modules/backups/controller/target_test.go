package controller_test

import (
	"net/url"
	"path"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

// resticReads is what restic 0.20.0 takes an sftp location for. One that
// starts with sftp:// is a URL, whose path is below the user's home unless a
// second slash follows the first; any other ends its host at the first colon.
func resticReads(t *testing.T, location string) (user, host, dir string) {
	t.Helper()
	if strings.HasPrefix(location, "sftp://") {
		u, err := url.Parse(location)
		if err != nil {
			t.Fatal(err)
		}
		return u.User.Username(), u.Hostname(), path.Clean(strings.TrimPrefix(u.Path, "/"))
	}
	who, dir, _ := strings.Cut(strings.TrimPrefix(location, "sftp:"), ":")
	user, host, _ = strings.Cut(who, "@")
	return user, host, path.Clean(dir)
}

// A location restic reads otherwise than it was meant is another folder for
// a host, and another server for whoever follows the recovery kit. The text
// for a name or an IPv4 address stays: it names repositories that exist.
func TestLocationAsResticReadsIt(t *testing.T) {
	for _, c := range []struct{ host, basePath, want string }{
		{"box.example", "/srv/backups", "sftp:bk@box.example:/srv/backups/web-1"},
		{"192.0.2.4", "/srv/backups", "sftp:bk@192.0.2.4:/srv/backups/web-1"},
		{"192.0.2.4", "/", "sftp:bk@192.0.2.4://web-1"},
		{"2001:db8::1", "/srv/backups", "sftp://bk@[2001:db8::1]//srv/backups/web-1"},
		{"::ffff:192.0.2.4", "/srv/backups", "sftp://bk@[::ffff:192.0.2.4]//srv/backups/web-1"},
		{"::1", "/", "sftp://bk@[::1]///web-1"},
	} {
		target := controller.Target{Kind: controller.KindSFTP, Host: c.host, Port: 22, User: "bk", BasePath: c.basePath}
		location := target.Location("web-1")
		if location != c.want {
			t.Errorf("%s on %s: location %s, want %s", c.basePath, c.host, location, c.want)
		}
		user, host, dir := resticReads(t, location)
		if want := path.Join(c.basePath, "web-1"); user != "bk" || host != c.host || dir != want {
			t.Errorf("restic reads %s as %s of %s on %s, want %s of bk on %s", location, dir, user, host, want, c.host)
		}
	}
}

// The kit's command has to work with nothing but restic and ssh, and bring
// back the files although a run writes its dumps after them. The kit is made
// before any plan is, so it tells how to find what each plan stored.
func TestKitOf(t *testing.T) {
	sftp := controller.Target{Kind: controller.KindSFTP, Host: "box.example", Port: 22, User: "bk", BasePath: "/srv/backups"}
	otherPort := sftp
	otherPort.Port = 23
	ipv6 := otherPort
	ipv6.Host = "2001:db8::1"
	const (
		files = " restore latest --tag run,kind:files --target /restore"
		own   = "; the command restores one snapshot, the newest of files. Each backup plan has files snapshots of its own, and volumes and " +
			"database dumps have theirs: to list them, put snapshots --tag run in place of restore and what follows it; to restore another, " +
			"put its id in place of latest --tag run,kind:files"
	)
	for _, c := range []struct {
		name            string
		target          controller.Target
		command, needed string
	}{
		{"s3", controller.Target{Kind: controller.KindS3, Endpoint: "https://minio:9000", Bucket: "b", Prefix: "p", AccessKeyID: "AKIA1"},
			"s3:https://minio:9000/b/p/web-1" + files, "the access key AKIA1 and its secret key for https://minio:9000" + own},
		{"b2", controller.Target{Kind: controller.KindB2, Bucket: "panel-backups", Region: "us-west-004", KeyID: "0012ab"},
			"s3:https://s3.us-west-004.backblazeb2.com/panel-backups/web-1" + files,
			"the Backblaze B2 application key 0012ab and the application key itself" + own},
		{"sftp", sftp, "sftp:bk@box.example:/srv/backups/web-1" + files, "any SSH access to bk@box.example:/srv/backups" + own},
		{"sftp on another port", otherPort, "sftp:bk@box.example:/srv/backups/web-1 -o sftp.args='-p 23'" + files,
			"any SSH access to bk@box.example:/srv/backups on port 23" + own},
		// A shell reads brackets without quotes as a pattern for file names.
		{"sftp at an IPv6 address", ipv6, "'sftp://bk@[2001:db8::1]//srv/backups/web-1' -o sftp.args='-p 23'" + files,
			"any SSH access to bk@[2001:db8::1]:/srv/backups on port 23" + own},
		{"s3 at an IPv6 address", controller.Target{Kind: controller.KindS3, Endpoint: "https://[2001:db8::1]:9000", Bucket: "b", AccessKeyID: "AKIA1"},
			"'s3:https://[2001:db8::1]:9000/b/web-1'" + files, "the access key AKIA1 and its secret key for https://[2001:db8::1]:9000" + own},
	} {
		location := c.target.Location("web-1")
		kit := controller.KitOf(c.target, location, "pw", "0.20.0")
		if want := "RESTIC_PASSWORD=<password> restic -r " + c.command; kit.RestoreCommand != want {
			t.Errorf("%s: restore command\n%s\nwant\n%s", c.name, kit.RestoreCommand, want)
		}
		if kit.AlsoNeeded != c.needed {
			t.Errorf("%s: also needed\n%s\nwant\n%s", c.name, kit.AlsoNeeded, c.needed)
		}
		if kit.Location != location || strings.Contains(location, "23") {
			t.Errorf("%s: location %q, want it as the host recorded it", c.name, kit.Location)
		}
	}
}
