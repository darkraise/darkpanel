// Package controller is the backups module's controller half: the fleet's
// backup destinations (M12 spec 2.1), whose credentials the controller
// seals and hands to the hosts that keep repositories there.
package controller

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/oklog/ulid/v2"
	"golang.org/x/crypto/ssh"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

const moduleID = "backups"

// LockKey is the lock key of every destination change.
const LockKey = moduleID + ":destinations"

const timeFormat = "2006-01-02T15:04:05.000000000Z"

// The destination kinds.
const (
	KindS3   = "s3"
	KindB2   = "b2"
	KindSFTP = "sftp"
)

// The keys of a destination's sealed secrets.
const (
	SecretS3Key  = "secretKey"
	SecretB2Key  = "applicationKey"
	SecretSSHKey = "privateKey"
)

const (
	defaultSFTPPort = 22
	maxSecretBytes  = 512
	maxPrefix       = 256
	maxBasePath     = 1024
	keyComment      = "darkpanel-backup"
)

// Built on first use: every agent links this controller-only package, and
// init-time values count against the agent's RSS budget (TestFootprint).
var (
	namePattern     = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,47}$`) })
	s3BucketPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,61}[a-z0-9])?$`) })
	b2BucketPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9-]{6,50}$`) })
	prefixPattern   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`) })
	s3RegionPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`) })
	b2RegionPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z]{2}-[a-z]+-[0-9]{3}$`) })
	s3KeyIDPattern  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9._+/=-]{1,128}$`) })
	b2KeyIDPattern  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`) })
	sftpHostPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`) })
	sftpUserPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`) })
	basePathPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`) })
)

// fields is fields_json: a destination's settings that are not secret.
// Kind, Endpoint, Bucket, Prefix, Region, Host, Port and BasePath say where
// its repositories are, and stay while the controller holds the password of
// one.
type fields struct {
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

// sameLocation reports whether a and b, of kinds ka and kb, name one
// location.
func sameLocation(ka string, a fields, kb string, b fields) bool {
	return ka == kb && a.Endpoint == b.Endpoint && a.Bucket == b.Bucket && a.Prefix == b.Prefix &&
		a.Region == b.Region && a.Host == b.Host && a.Port == b.Port && a.BasePath == b.BasePath
}

// row is a stored destination.
type row struct {
	ID, Name, Kind string
	Fields         fields
	SecretCT       []byte
	SecretsTag     string
	Version        int
	Restored       int // Version at a restore of the controller, until an update brings a secret; 0 otherwise
	PublicKey      string
	CreatedAt      time.Time
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func errNotFound(id string) error {
	return errcode.New(errcode.NotFound, "no backup destination "+id)
}

func refusal(fs []errcode.FieldError) error {
	return &errcode.Error{Code: errcode.InvalidInput, Detail: "the destination settings are invalid", Fields: fs}
}

func invalid(path, msg string) error {
	return refusal([]errcode.FieldError{{Path: path, Message: msg}})
}

// checkSecret is the message refusing a secret value, or "".
func checkSecret(s string) string {
	switch {
	case len(s) > maxSecretBytes:
		return fmt.Sprintf("is at most %d bytes", maxSecretBytes)
	case strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return "holds no space or control character"
	}
	return ""
}

// endpoint is s, an https URL of a host and optional port, without a
// trailing slash; ok is false for anything else.
func endpoint(s string) (string, bool) {
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(s, "#") || (u.Path != "" && u.Path != "/") {
		return "", false
	}
	if !hostOrIP(u.Hostname()) {
		return "", false
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
			return "", false
		}
	}
	return "https://" + u.Host, true
}

func checkPrefix(p string) bool {
	if p == "" {
		return true
	}
	if len(p) > maxPrefix || !prefixPattern().MatchString(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func hostOrIP(h string) bool {
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Zone() == ""
	}
	return sftpHostPattern().MatchString(h)
}

// sshHost is host as ssh looks for it in known_hosts: an address in its
// short form, however it was written.
func sshHost(host string) string {
	if a, err := netip.ParseAddr(host); err == nil {
		return a.String()
	}
	return host
}

// knownHostsLine checks line as one known_hosts entry for host on port and
// returns it trimmed.
func knownHostsLine(line, host string, port int) (string, string) {
	line = strings.TrimSpace(line)
	if line == "" || strings.ContainsAny(line, "\r\n") {
		return "", "must be one known_hosts line"
	}
	marker, hosts, _, _, rest, err := ssh.ParseKnownHosts([]byte(line))
	switch {
	case err != nil, len(strings.TrimSpace(string(rest))) > 0:
		return "", "must be a known_hosts line: the host, the key type and the base64 key"
	case marker != "":
		return "", "must be a plain known_hosts line, without " + marker
	}
	want := host
	if port != defaultSFTPPort {
		want = "[" + host + "]:" + strconv.Itoa(port)
	}
	for _, h := range hosts {
		if strings.EqualFold(h, want) {
			return line, ""
		}
	}
	return "", "must name the host as " + want
}

// definition is what create and update both take.
type definition struct {
	Name, Kind string
	S3         *S3Input
	B2         *B2Input
	SFTP       *SFTPInput
}

// build checks d and returns its fields and secrets. prev holds the stored
// secrets an update keeps when it gives none; nil on create and when the
// kind changes.
func build(d definition, prev map[string]string) (fields, map[string]string, []errcode.FieldError) {
	var fs []errcode.FieldError
	add := func(path, msg string) { fs = append(fs, errcode.FieldError{Path: path, Message: msg}) }
	given := map[string]bool{KindS3: d.S3 != nil, KindB2: d.B2 != nil, KindSFTP: d.SFTP != nil}
	for _, k := range []string{KindS3, KindB2, KindSFTP} {
		switch {
		case k == d.Kind && !given[k]:
			add("/"+k, "the "+k+" settings are required")
		case k != d.Kind && given[k]:
			add("/"+k, "a "+d.Kind+" destination takes no "+k+" settings")
		}
	}
	if len(fs) > 0 {
		return fields{}, nil, fs
	}
	// secret is the value given, or the stored one an update keeps.
	secret := func(at, key, v string) string {
		if v == "" {
			if v = prev[key]; v == "" {
				add(at, "is required")
			}
			return v
		}
		if msg := checkSecret(v); msg != "" {
			add(at, msg)
		}
		return v
	}
	var f fields
	s := map[string]string{}
	switch d.Kind {
	case KindS3:
		in := d.S3
		ep, ok := endpoint(in.Endpoint)
		if !ok {
			add("/s3/endpoint", "is an https URL of a host and optional port, with no path, user, query or fragment")
		}
		if !s3BucketPattern().MatchString(in.Bucket) {
			add("/s3/bucket", "is 3 to 63 lower case letters, digits, dots or hyphens")
		}
		if !checkPrefix(in.Prefix) {
			add("/s3/prefix", "is up to 256 characters of path segments of letters, digits, dots, underscores or hyphens")
		}
		if in.Region != "" && !s3RegionPattern().MatchString(in.Region) {
			add("/s3/region", "is up to 32 lower case letters, digits or hyphens")
		}
		if !s3KeyIDPattern().MatchString(in.AccessKeyID) {
			add("/s3/accessKeyId", "is 1 to 128 letters, digits or . _ + / = -")
		}
		s[SecretS3Key] = secret("/s3/secretKey", SecretS3Key, in.SecretKey)
		f = fields{Endpoint: ep, Bucket: in.Bucket, Prefix: in.Prefix, Region: in.Region, AccessKeyID: in.AccessKeyID}
	case KindB2:
		in := d.B2
		if !b2BucketPattern().MatchString(in.Bucket) {
			add("/b2/bucket", "is 6 to 50 letters, digits or hyphens")
		}
		if !checkPrefix(in.Prefix) {
			add("/b2/prefix", "is up to 256 characters of path segments of letters, digits, dots, underscores or hyphens")
		}
		if !b2RegionPattern().MatchString(in.Region) {
			add("/b2/region", "is the bucket's region, such as us-west-004")
		}
		if !b2KeyIDPattern().MatchString(in.KeyID) {
			add("/b2/keyId", "is 1 to 64 letters or digits")
		}
		s[SecretB2Key] = secret("/b2/applicationKey", SecretB2Key, in.ApplicationKey)
		f = fields{Bucket: in.Bucket, Prefix: in.Prefix, Region: in.Region, KeyID: in.KeyID}
	case KindSFTP:
		in := d.SFTP
		host, port := sshHost(in.Host), in.Port
		if port == 0 {
			port = defaultSFTPPort
		}
		okHost := hostOrIP(host)
		if !okHost {
			add("/sftp/host", "is a host name of letters, digits, dots or hyphens, or an IP address without brackets or a zone")
		}
		if port < 1 || port > 65535 {
			add("/sftp/port", "is 1 to 65535")
		}
		if !sftpUserPattern().MatchString(in.User) {
			add("/sftp/user", "is 1 to 32 lower case letters, digits, underscores or hyphens, starting with a letter or underscore")
		}
		if len(in.BasePath) > maxBasePath || !basePathPattern().MatchString(in.BasePath) || path.Clean(in.BasePath) != in.BasePath {
			add("/sftp/basePath", "is an absolute, clean path of letters, digits, dots, underscores, hyphens or slashes")
		}
		line, msg := knownHostsLine(in.KnownHosts, host, port)
		if msg != "" && okHost {
			add("/sftp/knownHosts", msg)
		}
		if k := prev[SecretSSHKey]; k != "" {
			s[SecretSSHKey] = k
		}
		f = fields{Host: host, Port: port, User: in.User, BasePath: in.BasePath, KnownHosts: line}
	}
	return f, s, fs
}

// checkName refuses a name another destination than id has.
func checkName(ctx context.Context, q querier, id, name string) ([]errcode.FieldError, error) {
	if !namePattern().MatchString(name) {
		return []errcode.FieldError{{Path: "/name",
			Message: "is 1 to 48 letters from A to Z, digits, spaces, dots, underscores or hyphens, starting with a letter or digit"}}, nil
	}
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM backups_destinations WHERE name = ? COLLATE NOCASE AND id <> ?`,
		name, id).Scan(&n); err != nil {
		return nil, fmt.Errorf("backups: check the destination name: %w", err)
	}
	if n > 0 {
		return []errcode.FieldError{{Path: "/name", Message: "another destination already has this name"}}, nil
	}
	return nil, nil
}

// check checks d for destination id ("" on create) and returns its fields
// and secrets.
func check(ctx context.Context, q querier, id string, d definition, prev map[string]string) (fields, map[string]string, error) {
	fs, err := checkName(ctx, q, id, d.Name)
	if err != nil {
		return fields{}, nil, err
	}
	f, s, more := build(d, prev)
	if fs = append(fs, more...); len(fs) > 0 {
		return fields{}, nil, refusal(fs)
	}
	return f, s, nil
}

// keyPair is a new ed25519 key pair: the OpenSSH private key and the
// authorized_keys line of its public key.
func keyPair() (private, public string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("backups: generate a key pair: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, keyComment)
	if err != nil {
		return "", "", fmt.Errorf("backups: encode the private key: %w", err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", fmt.Errorf("backups: encode the public key: %w", err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + keyComment
	return string(pem.EncodeToMemory(block)), line, nil
}

func newTag() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("backups: secrets tag: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func sealAD(id string) string { return "backups_destinations.secret_ct." + id }

func seal(env core.Env, id string, s map[string]string) ([]byte, error) {
	plain, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("backups: encode the destination secrets: %w", err)
	}
	ct, err := env.Sealer.Seal(sealAD(id), plain)
	if err != nil {
		return nil, fmt.Errorf("backups: seal the destination secrets: %w", err)
	}
	return ct, nil
}

func open(sealer core.Sealer, r row) (map[string]string, error) {
	plain, err := sealer.Open(sealAD(r.ID), r.SecretCT)
	if err != nil {
		return nil, fmt.Errorf("backups: open the secrets of destination %s: %w", r.ID, err)
	}
	s := map[string]string{}
	if err := json.Unmarshal(plain, &s); err != nil {
		return nil, fmt.Errorf("backups: read the secrets of destination %s: %w", r.ID, err)
	}
	return s, nil
}

const rowColumns = `id, name, kind, fields_json, secret_ct, secrets_tag, credentials_version, restored_version, public_key, created_at`

func loadRows(ctx context.Context, q querier, id string) ([]row, error) {
	query := `SELECT ` + rowColumns + ` FROM backups_destinations`
	var args []any
	if id != "" {
		query += ` WHERE id = ?`
		args = append(args, id)
	}
	rows, err := q.QueryContext(ctx, query+` ORDER BY name COLLATE NOCASE, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("backups: read destinations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []row
	for rows.Next() {
		var r row
		var f, created string
		if err := rows.Scan(&r.ID, &r.Name, &r.Kind, &f, &r.SecretCT, &r.SecretsTag, &r.Version, &r.Restored, &r.PublicKey, &created); err != nil {
			return nil, fmt.Errorf("backups: read destinations: %w", err)
		}
		if err := json.Unmarshal([]byte(f), &r.Fields); err != nil {
			return nil, fmt.Errorf("backups: destination %s fields: %w", r.ID, err)
		}
		if r.CreatedAt, err = time.Parse(timeFormat, created); err != nil {
			return nil, fmt.Errorf("backups: destination %s created_at: %w", r.ID, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func load(ctx context.Context, q querier, id string) (row, error) {
	rows, err := loadRows(ctx, q, id)
	if err != nil {
		return row{}, err
	}
	if len(rows) == 0 {
		return row{}, errNotFound(id)
	}
	return rows[0], nil
}

// user is a host that counts as using a destination. A revoked host does,
// since it can be enrolled again under its record; one that gave its
// repository up does not, nor does one whose record is gone.
type user struct {
	ID, Name   string
	Password   bool // the controller holds the password of its repository
	SetUp      bool // an admin's setup of its repository stands
	FromBackup bool // the setup is known only from the backup the controller was restored from
	Attached   bool // it has its repository there; what it said before its setup was undone does not count
	Enrolled   bool
	Asked      bool   // the controller asked it to forget its repository, and no setup followed
	Offered    int    // the credentials version the controller last sent it
	Pushed     int    // the credentials version that arrived there
	Version    int    // the credentials version it last said it holds
	Location   string // where an admin set its repository up
	Claimed    string // where it last said that it has it
	SettingUp  string // a setup of its repository that can still complete; only recipients reads it
}

// canForget reports whether u can be asked to forget its repository.
func (u user) canForget() bool { return u.Attached && u.Enrolled }

// mustForget reports whether a destination is deleted only once u forgot its
// repository there. One that no admin set up can be given up as well, since
// only u itself says that it has it.
func (u user) mustForget() bool { return u.canForget() && u.SetUp }

// newer reports whether u holds newer credentials than destination r, as after
// the controller was restored from a backup: a version that r has not reached,
// or one from after the backup that this controller did not send. A host
// without its repository holds none.
func (u user) newer(r row) bool {
	return u.Attached && (u.Version > r.Version || r.Restored > 0 && u.Version > max(r.Restored, u.Offered))
}

// withheld reports whether u has a repository although no setup of it stands,
// so that it is sent no credentials.
func (u user) withheld() bool { return u.Attached && !u.SetUp }

// behind reports whether u holds older credentials than r. What is not sent to
// it only its own word tells.
func (u user) behind(r row) bool {
	holds := u.Pushed
	if u.withheld() {
		holds = u.Version
	}
	return u.Attached && holds < r.Version && !u.newer(r)
}

// users reads who uses destination id. That a host forgot its repository no
// longer counts once a later setup did not complete, unless that failed and was
// undone and so left nothing: it may have left the repository on the host, which
// only the host can say.
func users(ctx context.Context, q querier, id string) ([]user, error) {
	rows, err := q.QueryContext(ctx, `SELECT h.id, h.name, p.password_ct IS NOT NULL, `+stands+`, p.from_backup,
			p.state = ? AND NOT `+setupOver+`, h.state = ?, p.offered_version, p.pushed_version, p.host_version,
			p.location, p.host_location,
			EXISTS (SELECT 1 FROM backups_given_up g WHERE g.host_id = p.host_id AND g.destination_id = p.destination_id
				AND g.at != '' AND g.version > 0) -- an update that withheld the credentials left version at 0
		FROM backups_repo_passwords p JOIN core_hosts h ON h.id = p.host_id
		WHERE p.destination_id = ? AND (p.state != ? OR EXISTS (
			SELECT 1 FROM core_composite_steps s JOIN core_changes c ON c.id = s.change_id
			WHERE s.host_id = p.host_id AND s.action = ? AND c.input_json ->> '$.destination' = p.destination_id
				AND c.output_json IS NULL AND c.state NOT IN (?, ?)
				AND c.id > coalesce((SELECT change_id FROM core_composite_steps
					WHERE child_change_id = p.attachment AND host_id = p.host_id), '')))
		ORDER BY 2 COLLATE NOCASE`, repoAttached, core.HostEnrolled, id, repoForgotten, refAttach.String(),
		core.StateFailed, core.StateReverted)
	if err != nil {
		return nil, fmt.Errorf("backups: read the repositories of destination %s: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	var out []user
	for rows.Next() {
		var u user
		if err := rows.Scan(&u.ID, &u.Name, &u.Password, &u.SetUp, &u.FromBackup, &u.Attached, &u.Enrolled, &u.Offered, &u.Pushed, &u.Version,
			&u.Location, &u.Claimed, &u.Asked); err != nil {
			return nil, fmt.Errorf("backups: read the repositories of destination %s: %w", id, err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// recipients are the hosts that may be sent the credentials of destination id:
// its users and, as such, those with a setup of their repository there that can
// still complete and stand: it runs or waits for its host, is not being undone,
// and the repository was not given up since it began.
func recipients(ctx context.Context, q querier, id string) ([]user, error) {
	hosts, err := users(ctx, q, id)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT c.id, h.id, h.name FROM core_changes c JOIN core_hosts h ON h.id = c.input_json ->> '$.hostId'
		WHERE c.action IN (?1, ?2) AND c.state IN (?3, ?4) AND c.input_json ->> '$.destination' = ?5
			AND NOT EXISTS (SELECT 1 FROM core_composites k WHERE k.change_id = c.id AND k.direction = 'unwind')
			AND NOT EXISTS (SELECT 1 FROM backups_given_up g WHERE g.host_id = h.id AND g.destination_id = ?5 AND g.at >= c.id)
		ORDER BY c.id`, refInit.Name, refAdopt.Name, core.StateApplying, core.StateRecovering, id)
	if err != nil {
		return nil, fmt.Errorf("backups: read the setups at destination %s: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var u user
		if err := rows.Scan(&u.SettingUp, &u.ID, &u.Name); err != nil {
			return nil, fmt.Errorf("backups: read the setups at destination %s: %w", id, err)
		}
		if at := slices.IndexFunc(hosts, func(h user) bool { return h.ID == u.ID }); at >= 0 {
			hosts[at].SettingUp = u.SettingUp
		} else {
			hosts = append(hosts, u)
		}
	}
	return hosts, rows.Err()
}

func userNames(users []user) []string {
	names := make([]string, len(users))
	for i, u := range users {
		names[i] = u.Name
	}
	return names
}

// userNamesOf names those of users that which picks.
func userNamesOf(users []user, which func(user) bool) []string {
	return userNames(slices.DeleteFunc(slices.Clone(users), func(u user) bool { return !which(u) }))
}

// newerOn are the users that hold newer credentials than r, by the word of a
// host that is sent r's. A revoked one is not, and cannot correct its word.
func newerOn(users []user, r row) []string {
	return userNamesOf(users, func(u user) bool { return u.SetUp && u.Enrolled && u.newer(r) })
}

// nextVersion is the credentials version of r's next change. It passes the
// versions of the hosts that are sent the change: they take none older than
// their own, and a controller restored from a backup is behind them.
func nextVersion(users []user, r row) int {
	v := r.Version
	for _, u := range users {
		if u.SetUp {
			v = max(v, u.Version)
		}
	}
	return v + 1
}

// listed is r as the reads and changes answer it.
func listed(ctx context.Context, q querier, r row) (Destination, error) {
	hosts, err := users(ctx, q, r.ID)
	if err != nil {
		return Destination{}, err
	}
	sent, err := recipients(ctx, q, r.ID)
	if err != nil {
		return Destination{}, err
	}
	d := view(r)
	d.Hosts = userNames(hosts)
	d.SettingUp = userNamesOf(sent, func(u user) bool { return u.SettingUp != "" })
	for _, u := range hosts {
		switch {
		case u.newer(r):
			d.NewerCredentials = append(d.NewerCredentials, u.Name)
		case u.behind(r):
			d.OutOfDate = append(d.OutOfDate, u.Name)
		}
		if !u.Password {
			d.WithoutPassword = append(d.WithoutPassword, u.Name)
		}
		if u.withheld() {
			d.CredentialsWithheld = append(d.CredentialsWithheld, u.Name)
		}
		if r.target().elsewhere(u.Location, u.Claimed) {
			d.Elsewhere = append(d.Elsewhere, u.Name)
		}
		if !u.canForget() {
			d.CannotForget = append(d.CannotForget, u.Name)
		}
	}
	return d, nil
}

// inUse refuses to delete destination name while hosts count as using it.
// Only a host that has its repository can forget it, and with that its copy of
// the password, which may be the only one besides the kit; whether another one
// will need its password again is for the admin to say, and so is whether to
// believe a host that no admin set up.
func inUse(name string, hosts []user) error {
	var forget, kit, claim, over, asked, giveUp []string
	for _, u := range hosts {
		if !u.canForget() {
			if u.Enrolled && u.Asked {
				asked = append(asked, u.Name)
			} else {
				giveUp = append(giveUp, u.Name)
			}
			continue
		}
		forget = append(forget, u.Name)
		if !u.Password {
			kit = append(kit, u.Name)
		}
		switch {
		case u.mustForget():
		case u.Password:
			over = append(over, u.Name)
		default:
			claim = append(claim, u.Name)
		}
	}
	detail := fmt.Sprintf("destination %s holds the repositories of %s", name, strings.Join(userNames(hosts), ", "))
	if len(forget) > 0 {
		detail += fmt.Sprintf("; forget the repository on %s first, or revoke a host that is gone for good", strings.Join(forget, ", "))
	}
	if len(kit) > 0 {
		detail += fmt.Sprintf("; save the recovery kit of %s before that, because the controller does not hold its password", strings.Join(kit, ", "))
	}
	if len(claim) > 0 {
		detail += fmt.Sprintf("; the controller has only the word of %s for a repository there: to delete the destination all the same, "+
			"name the host in giveUp", strings.Join(claim, ", "))
	}
	if len(over) > 0 {
		names := strings.Join(over, ", ")
		detail += fmt.Sprintf("; no setup of the repository of %s stands any more: to delete the destination without a forget, and with it the password "+
			"the controller holds for %s, name the host in giveUp", names, names)
	}
	if len(asked) > 0 {
		detail += fmt.Sprintf("; %s has yet to confirm that it forgot its repository, which the controller learns within a minute while it is online: try again then, "+
			"and name the host in giveUp only if this stays so", strings.Join(asked, ", "))
	}
	if len(giveUp) > 0 {
		detail += fmt.Sprintf("; on %s the repository cannot be forgotten, because the host is not enrolled or does not have it now: "+
			"attach it there again, or name the host in giveUp if it will never need the repository's password again", strings.Join(giveUp, ", "))
	}
	return errcode.New(errcode.BackupsDestinationInUse, detail)
}

// pinned refuses to move destination r to the location of kind and f while the
// controller holds the password of a repository at the one it has, also of one
// its host has forgotten. A setup that failed holds nothing in place: its
// destination may have been the wrong one.
func pinned(ctx context.Context, q querier, r row, kind string, f fields) error {
	if sameLocation(r.Kind, r.Fields, kind, f) {
		return nil
	}
	held, err := holders(ctx, q, r.ID)
	held = slices.DeleteFunc(held, func(h holder) bool { return !h.Held })
	if err != nil || len(held) == 0 {
		return err
	}
	return errcode.New(errcode.BackupsDestinationInUse, fmt.Sprintf("destination %s keeps its kind and location, since the repositories of %s are there; "+
		"add another destination for the new location", r.Name, holderNames(held)))
}

// location is a destination's restic location, without a host's name.
func (r row) location() string { return r.target().Base() }

// place is location for people: restic's form of it leaves out the port of an
// SFTP server.
func (r row) place() string {
	if r.Kind == KindSFTP && r.Fields.Port != defaultSFTPPort {
		return fmt.Sprintf("%s (port %d)", r.location(), r.Fields.Port)
	}
	return r.location()
}

// target is what a host needs to reach the destination.
func (r row) target() Target {
	f := r.Fields
	return Target{Kind: r.Kind, Endpoint: f.Endpoint, Bucket: f.Bucket, Prefix: f.Prefix, Region: f.Region,
		AccessKeyID: f.AccessKeyID, KeyID: f.KeyID, Host: f.Host, Port: f.Port, User: f.User, BasePath: f.BasePath,
		KnownHosts: f.KnownHosts}
}

func view(r row) Destination {
	d := Destination{ID: r.ID, Name: r.Name, Kind: r.Kind, Location: r.location(), CredentialsVersion: r.Version,
		Hosts: []string{}, OutOfDate: []string{}, CreatedAt: r.CreatedAt}
	f := r.Fields
	// A destination never lacks its secret: create requires it and update
	// keeps it.
	switch r.Kind {
	case KindS3:
		d.S3 = &S3View{Endpoint: f.Endpoint, Bucket: f.Bucket, Prefix: f.Prefix, Region: f.Region, AccessKeyID: f.AccessKeyID,
			SecretKeyStored: true}
	case KindB2:
		d.B2 = &B2View{Bucket: f.Bucket, Prefix: f.Prefix, Region: f.Region, KeyID: f.KeyID, ApplicationKeyStored: true}
	case KindSFTP:
		d.SFTP = &SFTPView{Host: f.Host, Port: f.Port, User: f.User, BasePath: f.BasePath, KnownHosts: f.KnownHosts,
			PublicKey: r.PublicKey}
	}
	return d
}

func destinationView(ctx context.Context, q querier, id string) (Destination, error) {
	r, err := load(ctx, q, id)
	if err != nil {
		return Destination{}, err
	}
	return listed(ctx, q, r)
}

// rowHash is a stored destination's state hash; the secrets count by their
// tag.
func rowHash(r row) string {
	b, _ := json.Marshal(r.Fields) // fields always marshal
	var sb strings.Builder
	for _, part := range []string{r.ID, r.Name, r.Kind, string(b), r.SecretsTag, strconv.Itoa(r.Version), r.PublicKey} {
		fmt.Fprintf(&sb, "%d:%s;", len(part), part)
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:])
}

func writeRow(ctx context.Context, tx *sql.Tx, r row) error {
	f, err := json.Marshal(r.Fields)
	if err != nil {
		return fmt.Errorf("backups: encode the destination settings: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO backups_destinations (`+rowColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, kind = excluded.kind, fields_json = excluded.fields_json,
		secret_ct = excluded.secret_ct, secrets_tag = excluded.secrets_tag, credentials_version = excluded.credentials_version,
		restored_version = excluded.restored_version, public_key = excluded.public_key`,
		r.ID, r.Name, r.Kind, string(f), r.SecretCT, r.SecretsTag, r.Version, r.Restored, r.PublicKey, r.CreatedAt.UTC().Format(timeFormat))
	if err != nil {
		return fmt.Errorf("backups: store the destination: %w", err)
	}
	return nil
}

// The effect of a destination change: its whole record but the secrets,
// which count by their tag and travel as the effect's sealed secret. The
// versions are Version: an undo raises the one of the credentials rather than
// restore it, and a restore of the controller sets the other.
const effectPrefix = moduleID + ".destination:"

type stateDoc struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Fields     fields `json:"fields"`
	SecretsTag string `json:"secretsTag"`
	PublicKey  string `json:"publicKey,omitempty"`
}

type versionDoc struct {
	Credentials int `json:"credentialsVersion"`
	Restored    int `json:"restoredVersion,omitempty"`
}

func doc(r *row) core.StateDoc {
	if r == nil {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(stateDoc{Name: r.Name, Kind: r.Kind, Fields: r.Fields, SecretsTag: r.SecretsTag, PublicKey: r.PublicKey}) // always marshals
	v, _ := json.Marshal(versionDoc{Credentials: r.Version, Restored: r.Restored})                                                 // always marshals
	return core.StateDoc{State: b, Version: v}
}

// write records the effect of moving destination id from now to want,
// stores want in one transaction that still finds now, together with what more
// stores, and marks the effect made. prev, when not nil, are now's secrets,
// which an undo puts back.
func write(ctx context.Context, env core.Env, now, want *row, prev map[string]string, more func(tx *sql.Tx) error) error {
	id := want.ID
	var secret []byte
	if prev != nil {
		var err error
		if secret, err = json.Marshal(prev); err != nil {
			return fmt.Errorf("backups: encode the previous secrets: %w", err)
		}
	}
	after := doc(want)
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: effectPrefix + id, Local: true, InverseLocal: true,
		Before: doc(now), After: &after,
	}, secret)
	if err != nil {
		return err
	}
	err = env.DB.Write(ctx, func(tx *sql.Tx) error {
		var hash string
		if cur, err := load(ctx, tx, id); err == nil {
			hash = rowHash(cur)
		} else if errcode.From(err).Code != errcode.NotFound {
			return err
		}
		if now == nil && hash != "" || now != nil && hash != rowHash(*now) {
			return core.Definite(errcode.New(errcode.PlanStateChanged, "destination "+id+" changed since it was read"))
		}
		if now != nil {
			// A host repository may have started using the destination since
			// the plan read it, and repo.init does not take this lock.
			if err := pinned(ctx, tx, *now, want.Kind, want.Fields); err != nil {
				return core.Definite(err)
			}
		}
		if fs, err := checkName(ctx, tx, id, want.Name); err != nil {
			return err
		} else if len(fs) > 0 {
			return core.Definite(refusal(fs))
		}
		if err := writeRow(ctx, tx, *want); err != nil || more == nil {
			return err
		}
		return more(tx)
	})
	if err != nil {
		if core.IsDefinite(err) {
			if serr := env.Effects.Skipped(ctx, seq); serr != nil {
				return errors.Join(err, serr)
			}
		}
		return err
	}
	return env.Effects.Made(ctx, seq, effectPrefix+id, after)
}

// sealed fills r's secrets: s sealed under a new tag, or the stored ones of
// was when s holds the same values.
func sealed(env core.Env, r *row, s, prev map[string]string, was *row) error {
	if was != nil && maps.Equal(s, prev) {
		r.SecretCT, r.SecretsTag = was.SecretCT, was.SecretsTag
		return nil
	}
	tag, err := newTag()
	if err != nil {
		return err
	}
	ct, err := seal(env, r.ID, s)
	if err != nil {
		return err
	}
	r.SecretCT, r.SecretsTag = ct, tag
	return nil
}

func describe(kind, name, location string) string {
	return fmt.Sprintf("%s destination %s: %s", kind, name, location)
}

// Actions are the destination actions and reads, all controller-side.
func Actions() []core.ActionDef {
	return append([]core.ActionDef{
		core.DefineMutating[DestinationInput, Destination](core.ActionSpec{
			Name: moduleID + ".destination.create", Version: 1, Class: core.ClassCompensable, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, LockKeys: []string{LockKey},
			Summary: "Add a fleet backup destination: an S3 or B2 bucket, or an SFTP server; its secrets are write-only.",
		}, destinationCreate{}),
		core.DefineMutating[DestinationUpdateInput, Destination](core.ActionSpec{
			Name: moduleID + ".destination.update", Version: 1, Class: core.ClassCompensable, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, LockKeys: []string{LockKey},
			Summary: "Change a backup destination; omitted secrets are kept, and its location stays while the controller holds the password of a repository there.",
		}, destinationUpdate{}),
		core.DefineMutating[IDInput, Destination](core.ActionSpec{
			Name: moduleID + ".destination.delete", Version: 1, Class: core.ClassIrreversible, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, LockKeys: []string{LockKey},
			Summary: "Delete a backup destination no host repository uses, with the repository passwords still held for it; the confirmation phrase is its name.",
		}, destinationDelete{}),
		core.DefineRead[NoInput, DestinationList](core.ActionSpec{
			Name: moduleID + ".destination.list", Version: 1, Side: core.SideController, MinScope: core.ScopeAdmin,
			HostData: core.HostDataFleet,
			Summary:  "List the backup destinations with their locations and the hosts using them; secrets are never returned.",
		}, destinationList{}),
		core.DefineRead[NoInput, DestinationNames](core.ActionSpec{
			Name: moduleID + ".destination.names", Version: 1, Side: core.SideController, HostData: core.HostDataNone,
			MinScope: core.ScopeAdmin, AnyHostScope: true,
			Summary: "List the backup destinations' ids, names and kinds, for an admin of any host to pick one.",
		}, destinationNames{}),
	}, append(repoInitActions(), credentialsActions()...)...)
}

type destinationCreate struct{}

func (in DestinationInput) definition() definition {
	return definition(in)
}

func (destinationCreate) Plan(ctx context.Context, env core.Env, in DestinationInput) (core.PlanOutcome, error) {
	f, _, err := check(ctx, env.DB.Read(), "", in.definition(), nil)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{{Op: "+", Text: describe(in.Kind, in.Name, row{Kind: in.Kind, Fields: f}.place())}}
	if in.Kind == KindSFTP {
		diff = append(diff, core.DiffLine{Op: "+", Text: "a new ed25519 key pair; add its public key to the server's authorized_keys"})
	}
	diff = append(diff, core.DiffLine{Op: " ", Text: "undone by deleting the destination"})
	return core.PlanOutcome{Diff: diff, Guards: []core.Guard{}, StateHash: "no destination " + strings.ToLower(in.Name)}, nil
}

func (destinationCreate) Apply(ctx context.Context, env core.Env, in DestinationInput) (Destination, error) {
	f, s, err := check(ctx, env.DB.Read(), "", in.definition(), nil)
	if err != nil {
		return Destination{}, core.Definite(err)
	}
	now := env.Clock.Now()
	id, err := ulid.New(ulid.Timestamp(now), rand.Reader)
	if err != nil {
		return Destination{}, fmt.Errorf("backups: destination id: %w", err)
	}
	r := row{ID: id.String(), Name: in.Name, Kind: in.Kind, Fields: f, Version: 1, CreatedAt: now}
	if in.Kind == KindSFTP {
		if s[SecretSSHKey], r.PublicKey, err = keyPair(); err != nil {
			return Destination{}, err
		}
	}
	if err := sealed(env, &r, s, nil, nil); err != nil {
		return Destination{}, err
	}
	if err := write(ctx, env, nil, &r, nil, nil); err != nil {
		return Destination{}, err
	}
	return destinationView(ctx, env.DB.Read(), r.ID)
}

func (destinationCreate) Verify(ctx context.Context, env core.Env, in DestinationInput, out Destination) error {
	r, err := load(ctx, env.DB.Read(), out.ID)
	if err != nil {
		return err
	}
	if r.Name != in.Name || r.Kind != in.Kind {
		return fmt.Errorf("backups: destination %s does not hold the created settings", out.ID)
	}
	return nil
}

func (destinationCreate) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	return observe(ctx, env, e)
}

func (destinationCreate) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	return undoCheck(ctx, env, effects)
}

func (destinationCreate) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	return core.InverseResult{}, inverse(ctx, env, e)
}

type destinationUpdate struct{}

func (in DestinationUpdateInput) definition() definition {
	return definition{Name: in.Name, Kind: in.Kind, S3: in.S3, B2: in.B2, SFTP: in.SFTP}
}

// keepsSecret says where in could bring a new secret and how, when it keeps
// the stored one of the destination, which is of kind; at is "" when it does
// not. Darkpanel makes the key of an sftp destination, so there is none to
// enter for it.
func (in DestinationUpdateInput) keepsSecret(kind string) (at, how string) {
	switch {
	case in.Kind != kind:
	case in.S3 != nil && in.S3.SecretKey == "":
		return "/s3/secretKey", "enter the current secret access key"
	case in.B2 != nil && in.B2.ApplicationKey == "":
		return "/b2/applicationKey", "enter the current application key"
	case in.SFTP != nil && !in.NewKeyPair:
		return "/newKeyPair", "make a new key pair and add its public key to the server"
	}
	return "", ""
}

// change is an update's move of destination r to want; prev are r's
// secrets. The setups of the withheld hosts end with it, so that hosts has them
// as hosts without one.
type change struct {
	r, want  row
	prev, s  map[string]string
	hosts    []user
	withheld []user
}

func (destinationUpdate) plan(ctx context.Context, env core.Env, in DestinationUpdateInput) (change, error) {
	q := env.DB.Read()
	r, err := load(ctx, q, in.ID)
	if err != nil {
		return change{}, err
	}
	prev, err := open(env.Sealer, r)
	if err != nil {
		return change{}, err
	}
	keep := prev
	if in.Kind != r.Kind {
		keep = nil
	}
	f, s, err := check(ctx, q, r.ID, in.definition(), keep)
	if err != nil {
		return change{}, err
	}
	if in.NewKeyPair && in.Kind != KindSFTP {
		return change{}, invalid("/newKeyPair", "only an sftp destination has a key pair")
	}
	if err := pinned(ctx, q, r, in.Kind, f); err != nil {
		return change{}, err
	}
	hosts, err := recipients(ctx, q, r.ID)
	if err != nil {
		return change{}, err
	}
	for i, name := range in.Withhold {
		if !slices.Contains(userNames(hosts), name) {
			return change{}, invalid(fmt.Sprintf("/withhold/%d", i), "is no host that uses the destination")
		}
	}
	withheld := leaveOut(hosts, in.Withhold)
	want := r
	want.Name, want.Kind, want.Fields = in.Name, in.Kind, f
	if at, how := in.keepsSecret(r.Kind); at == "" {
		want.Restored = 0
	} else if newer := newerOn(hosts, r); len(newer) > 0 {
		// The secret of the backup would take the place of the current one.
		return change{}, invalid(at, "newer credentials than the controller's are on "+strings.Join(newer, ", ")+
			", by the word of the hosts, as after the controller was restored from a backup: "+how+
			", or name in withhold a host that is to be sent none")
	}
	want.Version = nextVersion(hosts, r)
	if in.Kind != KindSFTP {
		want.PublicKey = ""
	}
	return change{r: r, want: want, prev: prev, s: s, hosts: hosts, withheld: withheld}, nil
}

// leaveOut ends, in hosts, the setups of those that names has, and returns them
// as they were.
func leaveOut(hosts []user, names []string) []user {
	var out []user
	for i, u := range hosts {
		if slices.Contains(names, u.Name) {
			out = append(out, u)
			hosts[i].SetUp, hosts[i].SettingUp = false, ""
		}
	}
	return out
}

// hash is the state hash of a plan of c, which says whom c sends the
// credentials. The next version is not in it: a host could raise the one it
// claims, and so make every plan stale.
func (c change) hash() string {
	hash := rowHash(c.r)
	for _, u := range c.hosts {
		if u.SetUp || u.SettingUp != "" {
			hash += fmt.Sprintf(";%s:%t,%s", u.ID, u.SetUp, u.SettingUp)
		}
	}
	return hash
}

// record stores what c changes of the hosts, in the transaction that stores the
// update env runs. Until that began, a host could refuse to forget its
// repository and so become one that is sent the credentials.
func (c change) record(ctx context.Context, env core.Env, tx *sql.Tx, withhold []string) error {
	hosts, err := recipients(ctx, tx, c.r.ID)
	if err != nil {
		return err
	}
	c.hosts, c.withheld = hosts, leaveOut(hosts, withhold)
	planned, err := plannedHash(ctx, tx, env.ChangeID)
	if err != nil {
		return err
	}
	if c.hash() != planned {
		return core.Definite(errcode.New(errcode.PlanStateChanged,
			"the hosts that are sent the credentials of destination "+c.r.Name+" changed since the plan was made; plan again"))
	}
	for _, u := range c.withheld {
		if _, err := tx.ExecContext(ctx, `INSERT INTO backups_given_up (origin, host_id, destination_id, at) VALUES (?, ?, ?, `+newestChange+`)`,
			env.ChangeID, u.ID, c.r.ID); err != nil {
			return fmt.Errorf("backups: record that %s is sent no credentials: %w", u.Name, err)
		}
	}
	for _, u := range c.hosts {
		if !u.SetUp || !u.FromBackup {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET from_backup = 0 WHERE host_id = ? AND destination_id = ?`,
			u.ID, c.r.ID); err != nil {
			return fmt.Errorf("backups: record that %s is sent credentials: %w", u.Name, err)
		}
	}
	return nil
}

func (h destinationUpdate) Plan(ctx context.Context, env core.Env, in DestinationUpdateInput) (core.PlanOutcome, error) {
	c, err := h.plan(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{
		{Op: "-", Text: describe(c.r.Kind, c.r.Name, c.r.place())},
		{Op: "+", Text: describe(c.want.Kind, c.want.Name, c.want.place())},
		{Op: " ", Text: fmt.Sprintf("credentials version %d to %d", c.r.Version, c.want.Version)},
	}
	if in.Kind == KindSFTP && (in.NewKeyPair || c.s[SecretSSHKey] == "") {
		diff = append(diff, core.DiffLine{Op: "+", Text: "a new ed25519 key pair; add its public key to the server's authorized_keys"})
	}
	if len(c.hosts) > 0 {
		diff = append(diff, core.DiffLine{Op: " ", Text: "used by " + strings.Join(userNames(c.hosts), ", ")})
	}
	withheld := userNames(c.withheld)
	if names := userNamesOf(c.hosts, func(u user) bool { return !u.SetUp && u.SettingUp == "" && !slices.Contains(withheld, u.Name) }); len(names) > 0 {
		diff = append(diff, core.DiffLine{Op: " ", Text: "not sent to " + strings.Join(names, ", ") +
			": no setup of its repository here by an admin stands"})
	}
	for _, u := range c.hosts {
		if u.SettingUp != "" && !u.SetUp {
			diff = append(diff, core.DiffLine{Op: " ", Text: "sent to " + u.Name + " too once change " + u.SettingUp +
				", a setup of its repository that has not ended, completes; name the host in withhold if it is not to have them"})
		}
	}
	if names := userNamesOf(c.hosts, func(u user) bool { return u.SetUp && u.FromBackup }); len(names) > 0 {
		diff = append(diff, core.DiffLine{Op: "+", Text: "sent to " + strings.Join(names, ", ") + " from now on: the controller knows of its setup " +
			"from the backup it was restored from; name the host in withhold if its repository was given up after that"})
	}
	if len(withheld) > 0 {
		diff = append(diff, core.DiffLine{Op: "-", Text: "sent to " + strings.Join(withheld, ", ") + " no more, until an admin sets its repository up again; " +
			"an undo does not change that"})
	}
	if at, _ := in.keepsSecret(c.r.Kind); at != "" {
		if names := userNamesOf(c.hosts, func(u user) bool { return u.newer(c.r) }); len(names) > 0 {
			diff = append(diff, core.DiffLine{Op: " ", Text: strings.Join(names, ", ") + " says that it holds newer credentials than the controller; " +
				"if the controller was restored from a backup, enter the current ones"})
		}
	}
	diff = append(diff, core.DiffLine{Op: " ",
		Text: "undone by restoring the previous settings and secrets as a new credentials version"})
	return core.PlanOutcome{Diff: diff, Guards: []core.Guard{}, StateHash: c.hash()}, nil
}

func (h destinationUpdate) Apply(ctx context.Context, env core.Env, in DestinationUpdateInput) (Destination, error) {
	c, err := h.plan(ctx, env, in)
	if err != nil {
		return Destination{}, core.Definite(err)
	}
	if in.Kind == KindSFTP && (in.NewKeyPair || c.s[SecretSSHKey] == "") {
		if c.s[SecretSSHKey], c.want.PublicKey, err = keyPair(); err != nil {
			return Destination{}, err
		}
	}
	if err := sealed(env, &c.want, c.s, c.prev, &c.r); err != nil {
		return Destination{}, err
	}
	if err := write(ctx, env, &c.r, &c.want, c.prev, func(tx *sql.Tx) error { return c.record(ctx, env, tx, in.Withhold) }); err != nil {
		return Destination{}, err
	}
	credentialsChanged()
	return destinationView(ctx, env.DB.Read(), c.r.ID)
}

func (destinationUpdate) Verify(ctx context.Context, env core.Env, in DestinationUpdateInput, out Destination) error {
	r, err := load(ctx, env.DB.Read(), in.ID)
	if err != nil {
		return err
	}
	if r.Name != in.Name || r.Kind != in.Kind || r.Version < out.CredentialsVersion {
		return fmt.Errorf("backups: destination %s does not hold the updated settings", in.ID)
	}
	return nil
}

func (destinationUpdate) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	return observe(ctx, env, e)
}

func (destinationUpdate) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	return undoCheck(ctx, env, effects)
}

func (destinationUpdate) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	if err := inverse(ctx, env, e); err != nil {
		return core.InverseResult{}, err
	}
	credentialsChanged()
	return core.InverseResult{}, nil
}

func observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	id := strings.TrimPrefix(e.Resource, effectPrefix)
	obs := core.Observation{Resource: e.Resource, Matches: 1, Exclusive: true}
	r, err := load(ctx, env.DB.Read(), id)
	switch {
	case errcode.From(err).Code == errcode.NotFound:
		obs.Current = doc(nil)
	case err != nil:
		return core.Observation{}, err
	default:
		obs.Current = doc(&r)
	}
	return obs, nil
}

// prior is a destination as an effect found it.
type prior struct {
	stateDoc
	versionDoc
}

// before is the destination e found, nil when there was none.
func before(e core.Effect) (*prior, error) {
	if string(e.Before.State) == "null" {
		return nil, nil
	}
	was := &prior{}
	if err := errors.Join(json.Unmarshal(e.Before.State, &was.stateDoc), json.Unmarshal(e.Before.Version, &was.versionDoc)); err != nil {
		return nil, fmt.Errorf("backups: read the effect's prior state: %w", err)
	}
	return was, nil
}

// undoRefusal refuses to put destination r back to was, or to delete it when
// was is nil, while the controller holds a repository password for its
// location: only backups.destination.delete takes passwords, after a plan that
// names their hosts. Nor does an undo replace credentials that a restored
// controller does not have, or the ones an admin entered because of that.
func undoRefusal(ctx context.Context, q querier, r row, was *prior) error {
	if was == nil {
		held, err := holders(ctx, q, r.ID)
		if err != nil {
			return err
		}
		if len(held) > 0 {
			return errcode.New(errcode.BackupsDestinationInUse, fmt.Sprintf("the repositories of %s are at destination %s; "+
				"delete the destination instead", holderNames(held), r.Name))
		}
		return notInSetup(ctx, q, r)
	}
	if err := pinned(ctx, q, r, was.Kind, was.Fields); err != nil {
		return err
	}
	if was.Restored > 0 && r.Restored == 0 {
		return errcode.New(errcode.BackupsDestinationInUse, fmt.Sprintf("the credentials that destination %s had before this change are those of "+
			"the backup the controller was restored from, which may have been out of date; change the destination and enter the ones to use instead", r.Name))
	}
	hosts, err := users(ctx, q, r.ID)
	if err != nil {
		return err
	}
	if newer := newerOn(hosts, r); len(newer) > 0 {
		return errcode.New(errcode.BackupsDestinationInUse, fmt.Sprintf("newer credentials of destination %s than the controller's are on %s, "+
			"by the word of the hosts, as after the controller was restored from a backup; change the destination and enter the current ones instead",
			r.Name, strings.Join(newer, ", ")))
	}
	return nil
}

// undoCheck refuses, before the engine claims it, an undo that inverse would
// refuse, so the destinations' lock key stays free for the delete.
func undoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	q := env.DB.Read()
	for _, e := range effects {
		was, err := before(e)
		if err != nil {
			return err
		}
		r, err := load(ctx, q, strings.TrimPrefix(e.Resource, effectPrefix))
		if errcode.From(err).Code == errcode.NotFound {
			continue
		}
		if err == nil {
			err = undoRefusal(ctx, q, r, was)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// inverse puts the destination an effect names back in its Before state:
// it deletes a created one, or restores an updated one's record and
// secrets as a new credentials version, unless undoRefusal refuses.
func inverse(ctx context.Context, env core.Env, e core.Effect) error {
	id := strings.TrimPrefix(e.Resource, effectPrefix)
	was, err := before(e)
	if err != nil {
		return core.Definite(err)
	}
	var prev map[string]string
	if was != nil {
		plain, err := env.Effects.Secret(ctx, e.Seq)
		if err != nil {
			return core.Definite(fmt.Errorf("backups: read the effect's prior secrets: %w", err))
		}
		if err := json.Unmarshal(plain, &prev); err != nil {
			return core.Definite(fmt.Errorf("backups: read the effect's prior secrets: %w", err))
		}
	}
	return env.DB.Write(ctx, func(tx *sql.Tx) error {
		r, err := load(ctx, tx, id)
		if err != nil {
			return core.Definite(err)
		}
		if err := undoRefusal(ctx, tx, r, was); err != nil {
			return core.Definite(err)
		}
		if was == nil {
			// undoRefusal let through only what hosts say of themselves.
			for _, q := range []string{
				`DELETE FROM backups_repo_passwords WHERE destination_id = ? AND password_ct IS NULL`,
				`DELETE FROM backups_destinations WHERE id = ?`,
			} {
				if _, err := tx.ExecContext(ctx, q, id); err != nil {
					return fmt.Errorf("backups: delete the destination: %w", err)
				}
			}
			return nil
		}
		if fs, err := checkName(ctx, tx, id, was.Name); err != nil {
			return err
		} else if len(fs) > 0 {
			return core.Definite(refusal(fs))
		}
		ct, err := seal(env, id, prev)
		if err != nil {
			return err
		}
		hosts, err := users(ctx, tx, id)
		if err != nil {
			return err
		}
		r.Version = nextVersion(hosts, r)
		r.Name, r.Kind, r.Fields, r.PublicKey = was.Name, was.Kind, was.Fields, was.PublicKey
		r.SecretCT, r.SecretsTag = ct, was.SecretsTag
		return writeRow(ctx, tx, r)
	})
}

type destinationDelete struct{}

// deletion is a destination that can be deleted, the hosts whose passwords for
// it the controller holds, and the hosts the input gives up although they never
// forgot their repositories.
type deletion struct {
	r       row
	held    []holder
	givenUp []string
}

// check refuses while a host uses the destination, unless it need not forget
// its repository and the input gives it up, or while a setup there is
// unfinished.
func (destinationDelete) check(ctx context.Context, q querier, in IDInput) (deletion, error) {
	r, err := load(ctx, q, in.ID)
	if err != nil {
		return deletion{}, err
	}
	if err := notInSetup(ctx, q, r); err != nil {
		return deletion{}, err
	}
	hosts, err := users(ctx, q, r.ID)
	if err != nil {
		return deletion{}, err
	}
	d := deletion{r: r}
	hosts = slices.DeleteFunc(hosts, func(u user) bool {
		if u.mustForget() || !slices.Contains(in.GiveUp, u.Name) && !slices.Contains(in.GiveUp, u.ID) {
			return false
		}
		d.givenUp = append(d.givenUp, u.Name)
		return true
	})
	if len(hosts) > 0 {
		return deletion{}, inUse(r.Name, hosts)
	}
	d.held, err = holders(ctx, q, r.ID)
	return d, err
}

func (d deletion) hash() string {
	hash := rowHash(d.r)
	for _, h := range d.held {
		hash += fmt.Sprintf(";%s:%x", h.ID, sha256.Sum256([]byte(h.Mark)))
	}
	return hash
}

// plannedHash is the state hash of the plan that change changeID applies.
func plannedHash(ctx context.Context, q querier, changeID string) (string, error) {
	var hash string
	err := q.QueryRowContext(ctx, `SELECT p.state_hash FROM core_changes c JOIN core_plans p ON p.id = c.plan_id
		WHERE c.id = ?`, changeID).Scan(&hash)
	if err != nil {
		return "", fmt.Errorf("backups: read the plan of change %s: %w", changeID, err)
	}
	return hash, nil
}

func (h destinationDelete) Plan(ctx context.Context, env core.Env, in IDInput) (core.PlanOutcome, error) {
	d, err := h.check(ctx, env.DB.Read(), in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{
		{Op: "-", Text: describe(d.r.Kind, d.r.Name, d.r.place())},
		{Op: " ", Text: "repositories already at this location are not touched"},
	}
	if held := slices.DeleteFunc(slices.Clone(d.held), func(h holder) bool { return !h.Held }); len(held) > 0 {
		diff = append(diff,
			core.DiffLine{Op: "-", Text: "the repository passwords the controller still holds for " + holderNames(held)},
			core.DiffLine{Op: " ", Text: "afterwards only the recovery kits of these hosts open their backups; a deleted password cannot be brought back"})
	}
	if made := slices.DeleteFunc(slices.Clone(d.held), func(h holder) bool { return h.Held }); len(made) > 0 {
		diff = append(diff, core.DiffLine{Op: "-", Text: "the passwords made for setups that did not complete on " + holderNames(made) +
			": nothing else opens a repository such a setup left behind"})
	}
	if len(d.givenUp) > 0 {
		diff = append(diff, core.DiffLine{Op: " ", Text: "given up without word from them that they forgot their repository, so they may need the password again: " +
			strings.Join(d.givenUp, ", ")})
	}
	return core.PlanOutcome{Diff: diff, Guards: []core.Guard{}, StateHash: d.hash(), Confirmation: d.r.Name}, nil
}

func (h destinationDelete) Apply(ctx context.Context, env core.Env, in IDInput) (Destination, error) {
	var out Destination
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		d, err := h.check(ctx, tx, in)
		if err != nil {
			return core.Definite(err)
		}
		// The engine compared the state before this transaction began.
		planned, err := plannedHash(ctx, tx, env.ChangeID)
		if err != nil {
			return err
		}
		if d.hash() != planned {
			return core.Definite(errcode.New(errcode.PlanStateChanged,
				"destination "+d.r.Name+" or the passwords held for it changed since the plan was made; plan again"))
		}
		out = view(d.r)
		for _, q := range []string{
			`DELETE FROM backups_repo_passwords WHERE destination_id = ?`,
			`DELETE FROM backups_spare_passwords WHERE destination_id = ?`,
			`DELETE FROM backups_given_up WHERE destination_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, d.r.ID); err != nil {
				return fmt.Errorf("backups: delete what is held for the destination: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM backups_destinations WHERE id = ?`, d.r.ID); err != nil {
			return fmt.Errorf("backups: delete the destination: %w", err)
		}
		return nil
	})
	return out, err
}

func (destinationDelete) Verify(ctx context.Context, env core.Env, in IDInput, _ Destination) error {
	_, err := load(ctx, env.DB.Read(), in.ID)
	switch {
	case errcode.From(err).Code == errcode.NotFound:
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("backups: destination %s still exists", in.ID)
}

// fleetAdmin refuses a caller below admin on the whole fleet; the route
// checks it too, and destinations hold every host's credentials.
func fleetAdmin(p core.Principal) error {
	a := p.HostAccess()
	if !a.Fleet || !a.AllHosts(core.ScopeAdmin) {
		return errcode.New(errcode.Forbidden, "backup destinations need the admin scope on the whole fleet")
	}
	return nil
}

// hostAdmin refuses a caller who is admin of no host; the route checks it
// too.
func hostAdmin(p core.Principal) error {
	if !p.HostAccess().AnyHost(core.ScopeAdmin) {
		return errcode.New(errcode.Forbidden, "backup destination names need the admin scope on a host")
	}
	return nil
}

type destinationList struct{}

func (destinationList) Read(ctx context.Context, env core.Env, _ NoInput) (DestinationList, error) {
	if err := fleetAdmin(env.Principal); err != nil {
		return DestinationList{}, err
	}
	q := env.DB.Read()
	rows, err := loadRows(ctx, q, "")
	if err != nil {
		return DestinationList{}, err
	}
	out := DestinationList{Destinations: make([]Destination, 0, len(rows))}
	for _, r := range rows {
		d, err := listed(ctx, q, r)
		if err != nil {
			return DestinationList{}, err
		}
		out.Destinations = append(out.Destinations, d)
	}
	return out, nil
}

type destinationNames struct{}

func (destinationNames) Read(ctx context.Context, env core.Env, _ NoInput) (DestinationNames, error) {
	if err := hostAdmin(env.Principal); err != nil {
		return DestinationNames{}, err
	}
	rows, err := loadRows(ctx, env.DB.Read(), "")
	if err != nil {
		return DestinationNames{}, err
	}
	out := DestinationNames{Destinations: make([]DestinationName, 0, len(rows))}
	for _, r := range rows {
		out.Destinations = append(out.Destinations, DestinationName{ID: r.ID, Name: r.Name, Kind: r.Kind, CredentialsVersion: r.Version})
	}
	return out, nil
}

// S3Input is an s3 destination's settings.
type S3Input struct {
	Endpoint    string `json:"endpoint" jsonschema:"minLength=1" jsonschema_description:"The S3 endpoint, an https URL of a host and optional port."`
	Bucket      string `json:"bucket" jsonschema:"minLength=1" jsonschema_description:"The bucket: 3 to 63 lower case letters, digits, dots or hyphens."`
	Prefix      string `json:"prefix,omitempty" jsonschema_description:"A path inside the bucket; the host repositories lie below it."`
	Region      string `json:"region,omitempty" jsonschema_description:"The bucket's region, when the provider needs one."`
	AccessKeyID string `json:"accessKeyId" jsonschema:"minLength=1" jsonschema_description:"The access key id."`
	SecretKey   string `json:"secretKey,omitempty" secret:"true" jsonschema_description:"The secret access key; write-only, required on create, and an update keeps a stored one it omits."`
}

// B2Input is a b2 destination's settings, used through Backblaze's
// S3-compatible endpoint of the bucket's region.
type B2Input struct {
	Bucket         string `json:"bucket" jsonschema:"minLength=1" jsonschema_description:"The bucket: 6 to 50 letters, digits or hyphens."`
	Prefix         string `json:"prefix,omitempty" jsonschema_description:"A path inside the bucket; the host repositories lie below it."`
	Region         string `json:"region" jsonschema:"minLength=1" jsonschema_description:"The bucket's region, such as us-west-004."`
	KeyID          string `json:"keyId" jsonschema:"minLength=1" jsonschema_description:"The application key's id."`
	ApplicationKey string `json:"applicationKey,omitempty" secret:"true" jsonschema_description:"The application key; write-only, required on create, and an update keeps a stored one it omits."`
}

// SFTPInput is an sftp destination's settings. Darkpanel makes its key
// pair.
type SFTPInput struct {
	Host       string `json:"host" jsonschema:"minLength=1" jsonschema_description:"The server's host name or IP address."`
	Port       int    `json:"port,omitempty" jsonschema:"minimum=1,maximum=65535" jsonschema_description:"The SSH port; 22 when omitted."`
	User       string `json:"user" jsonschema:"minLength=1" jsonschema_description:"The user to sign in as."`
	BasePath   string `json:"basePath" jsonschema:"minLength=1" jsonschema_description:"An absolute, clean path; the host repositories lie below it."`
	KnownHosts string `json:"knownHosts" jsonschema:"minLength=1" jsonschema_description:"The server's known_hosts line, naming the host (as [host]:port off port 22)."`
}

// DestinationInput is the input of backups.destination.create/v1: the
// settings object named by kind and no other.
type DestinationInput struct {
	Name string     `json:"name" jsonschema:"pattern=^[A-Za-z0-9][A-Za-z0-9 ._-]{0\\,47}$" jsonschema_description:"The name: 1 to 48 letters, digits, spaces, dots, underscores or hyphens, starting with a letter or digit."`
	Kind string     `json:"kind" jsonschema:"enum=s3,enum=b2,enum=sftp" jsonschema_description:"The destination kind."`
	S3   *S3Input   `json:"s3,omitempty" jsonschema_description:"The settings of an s3 destination."`
	B2   *B2Input   `json:"b2,omitempty" jsonschema_description:"The settings of a b2 destination."`
	SFTP *SFTPInput `json:"sftp,omitempty" jsonschema_description:"The settings of an sftp destination."`
}

// DestinationUpdateInput is the input of backups.destination.update/v1. It
// replaces the destination's settings, except a secret it omits; the kind
// and location stay while the controller holds the password of a repository
// there. Every update raises the credentials version.
type DestinationUpdateInput struct {
	ID         string     `json:"id" jsonschema:"minLength=1" jsonschema_description:"The destination's id."`
	Name       string     `json:"name" jsonschema:"pattern=^[A-Za-z0-9][A-Za-z0-9 ._-]{0\\,47}$" jsonschema_description:"The name, as backups.destination.create takes it."`
	Kind       string     `json:"kind" jsonschema:"enum=s3,enum=b2,enum=sftp" jsonschema_description:"The destination kind."`
	S3         *S3Input   `json:"s3,omitempty" jsonschema_description:"The settings of an s3 destination."`
	B2         *B2Input   `json:"b2,omitempty" jsonschema_description:"The settings of a b2 destination."`
	SFTP       *SFTPInput `json:"sftp,omitempty" jsonschema_description:"The settings of an sftp destination."`
	NewKeyPair bool       `json:"newKeyPair,omitempty" jsonschema_description:"Make a new key pair for an sftp destination; its public key replaces the old one on the server."`
	Withhold   []string   `json:"withhold,omitempty" jsonschema_description:"Hosts of the destination to send no credentials from this update on, until an admin sets their repository up there again; the host is not asked, and an undo does not change it. For a host that is not to have the new credentials but does not forget its repository, or says that it has none."`
}

// IDInput is the input of backups.destination.delete/v1.
type IDInput struct {
	ID     string   `json:"id" jsonschema:"minLength=1" jsonschema_description:"The destination's id."`
	GiveUp []string `json:"giveUp,omitempty" jsonschema_description:"Hosts from the destination's cannotForget or credentialsWithheld to give up, by name or id: their repository passwords are deleted too, though they may still need them."`
}

// NoInput is the input of the destination reads.
type NoInput struct{}

// S3View is an s3 destination's settings as reads show them.
type S3View struct {
	Endpoint        string `json:"endpoint"`
	Bucket          string `json:"bucket"`
	Prefix          string `json:"prefix"`
	Region          string `json:"region"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretKeyStored bool   `json:"secretKeyStored"`
}

// B2View is a b2 destination's settings as reads show them.
type B2View struct {
	Bucket               string `json:"bucket"`
	Prefix               string `json:"prefix"`
	Region               string `json:"region"`
	KeyID                string `json:"keyId"`
	ApplicationKeyStored bool   `json:"applicationKeyStored"`
}

// SFTPView is an sftp destination's settings as reads show them, with the
// public key to add to the server's authorized_keys.
type SFTPView struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	User       string `json:"user"`
	BasePath   string `json:"basePath"`
	KnownHosts string `json:"knownHosts"`
	PublicKey  string `json:"publicKey"`
}

// Destination is a backup destination as reads and changes answer it. Hosts
// names the hosts whose repositories use it, not those that forgot theirs.
// OutOfDate names the hosts in Hosts the controller has not yet delivered
// CredentialsVersion to: "Credentials out of date". After a restore of the
// controller they are sent only what the next update stores.
type Destination struct {
	ID                  string    `json:"id"`
	Name                string    `json:"name"`
	Kind                string    `json:"kind"`
	Location            string    `json:"location"`
	CredentialsVersion  int       `json:"credentialsVersion"`
	Hosts               []string  `json:"hosts"`
	OutOfDate           []string  `json:"outOfDate"`
	SettingUp           []string  `json:"settingUp,omitempty" jsonschema_description:"Hosts with a setup of their repository here, or an adoption of its password, that can still complete. After that they are sent the credentials, unless an update names them in withhold before. A host that is set up here for the first time is not in hosts."`
	NewerCredentials    []string  `json:"newerCredentials,omitempty" jsonschema_description:"Those of hosts that say they hold newer credentials than the controller, as after it was restored from a backup. While one of them is enrolled and not in credentialsWithheld, the next update has to bring the current secret, or a new key pair for sftp, or name the host in withhold."`
	CredentialsWithheld []string  `json:"credentialsWithheld,omitempty" jsonschema_description:"Those of hosts that say they have a repository here but are sent no credentials, because no setup of it by an admin of the fleet stands: the controller knows of none, it was undone, the host was asked to forget the repository since, or an update named the host in withhold. If the host is to back up here, give the controller the password of its recovery kit with backups.repo.adopt: the host keeps its backup plans and is sent the credentials from then on. backups.destination.delete takes these hosts in giveUp."`
	WithoutPassword     []string  `json:"withoutPassword,omitempty" jsonschema_description:"Those of hosts whose repository password the controller does not hold. Once such a host is lost, only its recovery kit opens its backups."`
	Elsewhere           []string  `json:"elsewhere,omitempty" jsonschema_description:"Those of hosts that say their repository lies elsewhere than the controller has it: not at this location, as after the controller was restored from a backup older than a move of the destination, or not where an admin set it up. The controller goes by what an admin did."`
	CannotForget        []string  `json:"cannotForget,omitempty" jsonschema_description:"Those of hosts that cannot forget their repository, because they are not enrolled or, by their own word, do not have it now. The next update still sends its credentials to one that says it has the repository again, unless the update names it in withhold. backups.destination.delete takes these hosts in giveUp."`
	CreatedAt           time.Time `json:"createdAt"`
	S3                  *S3View   `json:"s3,omitempty" jsonschema:"nullable"`
	B2                  *B2View   `json:"b2,omitempty" jsonschema:"nullable"`
	SFTP                *SFTPView `json:"sftp,omitempty" jsonschema:"nullable"`
}

// DestinationList is the output of backups.destination.list/v1.
type DestinationList struct {
	Destinations []Destination `json:"destinations"`
}

// DestinationName is one destination in backups.destination.names/v1.
type DestinationName struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Kind               string `json:"kind"`
	CredentialsVersion int    `json:"credentialsVersion"`
}

// DestinationNames is the output of backups.destination.names/v1.
type DestinationNames struct {
	Destinations []DestinationName `json:"destinations"`
}
