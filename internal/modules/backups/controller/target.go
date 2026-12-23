package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// Target is what a host needs to reach a destination: its kind and the
// settings that are not secret.
type Target struct {
	Kind        string `json:"kind" jsonschema:"enum=s3,enum=b2,enum=sftp"`
	Endpoint    string `json:"endpoint,omitempty"`
	Bucket      string `json:"bucket,omitempty"`
	Prefix      string `json:"prefix,omitempty"`
	Region      string `json:"region,omitempty"`
	AccessKeyID string `json:"accessKeyId,omitempty"`
	KeyID       string `json:"keyId,omitempty"`
	Host        string `json:"host,omitempty"`
	Port        int    `json:"port,omitempty"`
	User        string `json:"user,omitempty"`
	BasePath    string `json:"basePath,omitempty"`
	KnownHosts  string `json:"knownHosts,omitempty"`
}

// Base is the destination's restic location, without a host's name.
func (t Target) Base() string {
	join := func(base string) string {
		if t.Prefix != "" {
			return base + "/" + t.Prefix
		}
		return base
	}
	switch t.Kind {
	case KindS3:
		return join("s3:" + t.Endpoint + "/" + t.Bucket)
	case KindB2:
		return join("s3:https://s3." + t.Region + ".backblazeb2.com/" + t.Bucket)
	case KindSFTP:
		if isIPv6(t.Host) {
			// restic cuts user@host:path at its first colon, so this address
			// needs a URL, whose path is absolute only after a second slash.
			return "sftp://" + t.User + "@[" + t.Host + "]/" + t.BasePath
		}
		return "sftp:" + t.User + "@" + t.Host + ":" + t.BasePath
	}
	return ""
}

func isIPv6(host string) bool {
	a, err := netip.ParseAddr(host)
	return err == nil && a.Is6()
}

// Location is the restic location of the repository of the host named
// hostName at the destination.
func (t Target) Location(hostName string) string { return t.Base() + "/" + hostName }

// AccessKey is the S3 access key id restic is given: the access key id of
// an s3 destination, the key id of a b2 one, "" for sftp.
func (t Target) AccessKey() string {
	switch t.Kind {
	case KindS3:
		return t.AccessKeyID
	case KindB2:
		return t.KeyID
	}
	return ""
}

// Kit is a repository's recovery kit: everything needed to restore from it
// without Darkpanel. Password is its only secret, and is empty in the
// output of a backups.repo.init that reused a password the controller
// already held.
type Kit struct {
	Caution        string `json:"caution,omitempty" jsonschema_description:"What of the kit only the host vouches for; absent when the controller does."`
	Location       string `json:"location"`
	Password       string `json:"password" secret:"true"`
	ResticVersion  string `json:"resticVersion"`
	RestoreCommand string `json:"restoreCommand"`
	AlsoNeeded     string `json:"alsoNeeded"`
}

// RevealedKit is the kit a host reveals, with what the controller needs to make
// it anew when it does not go by its own settings of the destination.
type RevealedKit struct {
	Kit
	Target Target `json:"target" jsonschema_description:"The destination's settings that are not secret: what it takes to add it again."`
}

// latestRunFiles is the newest snapshot of files that a run took, as restic
// restore finds it. A run stores its dumps last, so its latest snapshot is
// normally one dump, and what a restore in place is about to overwrite is
// stored as kind:files too, but without the tag run.
const latestRunFiles = "latest --tag run,kind:files"

// KitOf is the recovery kit of the repository at location of the
// destination t, opened with password, made with restic version. Its
// restore command names the password as the literal text <password>, so
// Password is the kit's only secret, and in quotes, since a host can choose the
// one it reveals and it is pasted into a shell. The kit is made before any
// backup plan, so it names none: it tells how to find what each of them stored.
func KitOf(t Target, location, password, version string) Kit {
	repo := location
	if strings.Contains(repo, "[") {
		// A shell reads the brackets of an IPv6 address as a file pattern.
		repo = "'" + repo + "'"
	}
	restic, needed := "RESTIC_PASSWORD='<password>' restic -r "+repo, t.alsoNeeded()
	if t.Kind == KindSFTP && t.Port != defaultSFTPPort {
		// No location names the port: only restic's URL form could.
		port := strconv.Itoa(t.Port)
		restic += " -o sftp.args='-p " + port + "'"
		needed += " on port " + port
	}
	return Kit{Location: location, Password: password, ResticVersion: version,
		RestoreCommand: restic + " restore " + latestRunFiles + " --target /restore",
		AlsoNeeded: needed + "; the command restores one snapshot, the newest of files. Each backup plan has files snapshots of its own, " +
			"and volumes and database dumps have theirs: to list them, put snapshots --tag run in place of restore and what follows it; " +
			"to restore another, put its id in place of " + latestRunFiles}
}

// versionPattern is a restic version as a kit names it.
var versionPattern = lazyregexp.New(`^[0-9]{1,4}(\.[0-9]{1,4}){1,3}$`)

// keepOlder ends the caution of a kit that only its host vouches for.
const keepOlder = " Keep any older kit of the repository, and try this one before you rely on it."

// RelayKit is the kit an admin is given for the one host hostID revealed. Its
// restore command is run as root wherever the backups are restored, and its
// password pasted beside it, so of the host's words only those are kept that
// can be nothing but a password, a version and a repository at a destination.
// They may be untrue. They may also be right where the controller is not, as
// after it was restored from an older backup, so a kit that is not the one the
// controller has on record says so. The destination's settings of now are those
// of a kit only while an admin's setup of the repository stands: whoever reads
// it may be an admin of this host alone, for whom the others are no business.
func RelayKit(ctx context.Context, env core.Env, hostID string, input, answer json.RawMessage) (json.RawMessage, error) {
	var in struct {
		Destination string `json:"destination"`
	}
	var k RevealedKit
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("backups: read which kit was asked for: %w", err)
	}
	bad := func(what string) error {
		return errcode.New(errcode.BackupsKitRefused, "the host's recovery kit is not shown: "+what)
	}
	if err := json.Unmarshal(answer, &k); err != nil {
		return nil, bad("it is not understood")
	}
	q := env.DB.Read()
	d, err := load(ctx, q, in.Destination)
	known := err == nil
	if err != nil && errcode.From(err).Code != errcode.NotFound {
		return nil, err
	}
	held, ok, err := heldPassword(ctx, q, env.Sealer, hostID, in.Destination)
	if err != nil {
		return nil, err
	}
	var place string
	var setUp bool
	if err := q.QueryRowContext(ctx, `SELECT p.location, `+stands+` FROM backups_repo_passwords p WHERE p.host_id = ? AND p.destination_id = ?`,
		hostID, in.Destination).Scan(&place, &setUp); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("backups: read the repository of %s at %s: %w", hostID, in.Destination, err)
	}
	ours, target := d.target(), k.Target
	if setUp && ours.holds(k.Location) {
		target = ours
	} else if target.Check() != nil {
		return nil, bad("the destination's settings in it are not valid")
	}
	if !target.holds(k.Location) {
		return nil, bad("its repository is not at the destination it names")
	}
	if !versionPattern.MatchString(k.ResticVersion) {
		return nil, bad("its restic version is not valid")
	}
	// A shell reads all else between single quotes as it is.
	if k.Password == "" || k.Password != held && strings.ContainsFunc(k.Password, func(r rune) bool { return r == '\'' || !unicode.IsPrint(r) }) {
		return nil, bad("its password holds a quote or a character that does not print, or is none")
	}
	var doubt string
	switch {
	case !known:
		doubt = "does not have the destination"
	case !ok:
		// Without a record of the repository no more is said: a host could
		// otherwise try out where the destination is.
		doubt = "holds no password for the repository"
	case !ours.holds(k.Location):
		doubt = "has the destination at another place, and has to have it moved there again if it was moved after the backup the controller was restored from"
	case held != k.Password:
		doubt = "holds another password for the repository"
	case ours.elsewhere(place, k.Location):
		doubt = "has the repository under another name"
	case target != ours:
		doubt = "has other settings for the destination"
	}
	if f := strings.Fields(target.KnownHosts); target != ours && len(f) > 3 {
		// What follows the key is a remark, which could say anything.
		target.KnownHosts = strings.Join(f[:3], " ")
	}
	kit := KitOf(target, target.Location(path.Base(k.Location)), k.Password, k.ResticVersion)
	if doubt != "" {
		kit.Caution = "Only the host vouches for this kit: the controller " + doubt + "." + keepOlder
	}
	return json.Marshal(RevealedKit{kit, target})
}

// alsoNeeded says what else restoring needs besides the kit.
func (t Target) alsoNeeded() string {
	switch t.Kind {
	case KindS3:
		return "the access key " + t.AccessKeyID + " and its secret key for " + t.Endpoint
	case KindB2:
		return "the Backblaze B2 application key " + t.KeyID + " and the application key itself"
	case KindSFTP:
		host := t.Host
		if isIPv6(host) {
			host = "[" + host + "]"
		}
		return "any SSH access to " + t.User + "@" + host + ":" + t.BasePath
	}
	return ""
}

// Check re-checks t as destination create and update check it, so a host
// never builds a restic location or ssh command from settings the
// controller would refuse; it answers the first setting that fails.
func (t Target) Check() error {
	bad := func(field string) error {
		return errcode.New(errcode.InvalidInput, "the destination's "+field+" is not valid")
	}
	if !checkPrefix(t.Prefix) {
		return bad("prefix")
	}
	switch t.Kind {
	case KindS3:
		if e, ok := endpoint(t.Endpoint); !ok || e != t.Endpoint {
			return bad("endpoint")
		}
		if !s3BucketPattern().MatchString(t.Bucket) {
			return bad("bucket")
		}
		if t.Region != "" && !s3RegionPattern().MatchString(t.Region) {
			return bad("region")
		}
		if !s3KeyIDPattern().MatchString(t.AccessKeyID) {
			return bad("access key id")
		}
	case KindB2:
		if !b2BucketPattern().MatchString(t.Bucket) {
			return bad("bucket")
		}
		if !b2RegionPattern().MatchString(t.Region) {
			return bad("region")
		}
		if !b2KeyIDPattern().MatchString(t.KeyID) {
			return bad("key id")
		}
	case KindSFTP:
		if !hostOrIP(t.Host) || sshHost(t.Host) != t.Host {
			return bad("host")
		}
		if !sftpUserPattern().MatchString(t.User) {
			return bad("user")
		}
		if t.Port < 1 || t.Port > 65535 {
			return bad("port")
		}
		if len(t.BasePath) > maxBasePath || !basePathPattern().MatchString(t.BasePath) || path.Clean(t.BasePath) != t.BasePath {
			return bad("base path")
		}
		if line, msg := knownHostsLine(t.KnownHosts, t.Host, t.Port); msg != "" || line != t.KnownHosts {
			return bad("known_hosts line")
		}
	default:
		return bad("kind")
	}
	return nil
}
