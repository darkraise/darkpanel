package controller_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os/exec"
	"path"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/platform"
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
		if want := "RESTIC_PASSWORD='<password>' restic -r " + c.command; kit.RestoreCommand != want {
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

// The password in a kit can be a host's own word, and it is pasted into the
// command. The shell hands restic whatever RelayKit lets through as it is.
func TestKitCommandTakesAnyPassword(t *testing.T) {
	const pasted = "$(echo run) `echo run`; echo run \\ \"$HOME\" #"
	target := controller.Target{Kind: controller.KindS3, Endpoint: "https://minio:9000", Bucket: "b", AccessKeyID: "AKIA1"}
	command := controller.KitOf(target, target.Location("web-1"), pasted, "0.20.0").RestoreCommand
	out, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", //nolint:gosec // G204: the shell is what the test is about
		`restic() { printf %s "$RESTIC_PASSWORD"; }; `+strings.Replace(command, "<password>", pasted, 1)).CombinedOutput()
	if err != nil || string(out) != pasted {
		t.Errorf("restic gets the password %q, %v; want %q", out, err, pasted)
	}
}

// The restore command of a kit is run as root wherever the backups are
// restored, and its password pasted into a shell beside it. So the controller
// makes the kit it passes on, and refuses one of which the host's own words
// would have to be believed.
func TestRelayKit(t *testing.T) {
	const at = "s3:https://minio:9000/b/p/web-1"
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	pw, _ := r.held()
	relay := func(destination string, edit func(k *controller.RevealedKit)) (controller.RevealedKit, error) {
		t.Helper()
		k := controller.RevealedKit{Kit: r.kit(repoHost), Target: r.here()}
		edit(&k)
		answer, err := json.Marshal(k)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := controller.RelayKit(context.Background(), core.Env{DB: r.env.db, Sealer: coretest.Sealer{}}, repoHost,
			json.RawMessage(`{"destination":"`+destination+`"}`), answer)
		if err != nil {
			return controller.RevealedKit{}, err
		}
		var out controller.RevealedKit
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out, nil
	}
	own := controller.RevealedKit{Kit: controller.KitOf(r.here(), at, pw, platform.ToolPins["restic"].Version), Target: r.here()}
	const known, gone = true, false
	evil := func(k *controller.RevealedKit) {
		k.RestoreCommand, k.AlsoNeeded = "id", "id"
	}
	for _, c := range []struct {
		name string
		edit func(k *controller.RevealedKit)
		// Whether the kit is shown while the controller has the destination, and
		// when it has not.
		known, gone bool
	}{
		{"an honest kit", func(*controller.RevealedKit) {}, true, true},
		{"another command and note", evil, true, true},
		{"a command in the location", func(k *controller.RevealedKit) { k.Location = at + "$(id)" }, false, false},
		{"a location elsewhere", func(k *controller.RevealedKit) { k.Location = "s3:https://minio:9000/other/web-1" }, false, false},
		{"a command in the version", func(k *controller.RevealedKit) { k.ResticVersion = "0.20.0; id" }, false, false},
		{"a command in the settings", func(k *controller.RevealedKit) {
			k.Target.Bucket = "b;id"
			k.Location = k.Target.Location("web-1")
		}, false, false},
		{"a command in the access key id", func(k *controller.RevealedKit) { k.Target.AccessKeyID = "$(id)" }, true, false},
		{"no settings", func(k *controller.RevealedKit) { k.Target = controller.Target{} }, true, false},
		{"a password that ends its quotes", func(k *controller.RevealedKit) { k.Password = "x'; id; '" }, false, false},
		{"a password of two lines", func(k *controller.RevealedKit) { k.Password = "x\nid" }, false, false},
		{"no password", func(k *controller.RevealedKit) { k.Password = "" }, false, false},
	} {
		for _, has := range []bool{known, gone} {
			destination, want := r.destination, c.known
			if !has {
				destination, want = "01M9599QM0ZZZZZZZZZZZZZZZZ", c.gone
			}
			got, err := relay(destination, c.edit)
			switch {
			case !want:
				wantCode(t, fmt.Sprintf("%s, destination known %v", c.name, has), err, errcode.Unavailable)
			case err != nil || got != own:
				t.Errorf("%s, destination known %v: %v, the kit\n%+v\nwant\n%+v", c.name, has, err, got, own)
			}
		}
	}

	// The controller's own password is what it is.
	r.forget(repoHost)
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	const quoted = "it's mine"
	if _, cv, err := r.adopt(repoHost, quoted); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	r.setUp(repoHost, true)
	if got, err := relay(r.destination, func(*controller.RevealedKit) {}); err != nil || got.Password != quoted {
		t.Errorf("a password the controller holds: %v, %q; want it shown", err, got.Password)
	}
	if _, err := relay(r.destination, func(k *controller.RevealedKit) { k.Password += "'" }); err == nil {
		t.Error("another password with a quote is shown")
	}
}
