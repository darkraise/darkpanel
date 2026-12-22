package controller_test

import (
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

// The kit's command has to work with nothing but restic and ssh, and bring
// back the files although a run writes its dumps after them.
func TestKitOf(t *testing.T) {
	sftp := controller.Target{Kind: controller.KindSFTP, Host: "box.example", Port: 22, User: "bk", BasePath: "/srv/backups"}
	otherPort := sftp
	otherPort.Port = 23
	const (
		files = " restore latest --tag kind:files --target /restore"
		own   = "; volumes and database dumps have snapshots of their own: list them with restic snapshots"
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
