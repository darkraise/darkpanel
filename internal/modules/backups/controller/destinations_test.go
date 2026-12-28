package controller_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkraise/darkpanel/internal/controller/auth"
	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

var t0 = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

var admin = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin, Source: "203.0.113.7",
	Access: core.Access{Admin: true, Fleet: true}}

const secret = "S3CRET-xyz"

type env struct {
	t      *testing.T
	db     *store.DB
	audit  *coretest.MemAudit
	clock  *coretest.FakeClock
	engine *lifecycle.Engine
}

// newEnv is a controller database with the core and backups migrations and
// an engine over the core and backups modules.
func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	coreSet, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	m := backups.Module()
	opts := store.MigrateOptions{Side: store.SideController, BinaryVersion: "test",
		BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: t0}
	set := store.MigrationSet{Module: backups.ID, FS: m.Manifest().Migrations[core.SideController]}
	if _, err := store.Migrate(ctx, db, opts, coreSet, []store.MigrationSet{set}); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, db: db, audit: &coretest.MemAudit{}, clock: coretest.NewFakeClock(t0)}
	params := auth.Params{Memory: 8, Iterations: 1, Parallelism: 1, SaltLen: 16, KeyLen: 32}
	a := auth.New(db, coretest.Sealer{}, e.clock, e.audit, auth.Options{Params: params})
	reg, err := core.NewRegistry(coreactions.Module(coreactions.Deps{Auth: a, Audit: e.audit}), m)
	if err != nil {
		t.Fatal(err)
	}
	e.engine, err = lifecycle.New(lifecycle.Config{
		Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: e.audit, Redact: schema.Redact,
		Base: core.Env{DB: db, Sealer: coretest.Sealer{}, Clock: e.clock, Log: slog.New(slog.DiscardHandler), Agents: coretest.MapHosts{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.engine.Close)
	return e
}

func ref(name string) core.ActionRef {
	return core.ActionRef{Name: "backups.destination." + name, Version: 1}
}

func (e *env) plan(name string, in any) (core.PlanView, error) {
	e.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.engine.Plan(context.Background(), admin, ref(name), raw, core.PlanOptions{})
}

// apply plans and applies name with the plan's confirmation phrase.
func (e *env) apply(name string, in any) (core.ChangeView, error) {
	e.t.Helper()
	pv, err := e.plan(name, in)
	if err != nil {
		return core.ChangeView{}, err
	}
	return e.engine.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
}

// run applies name, wants it completed and returns its output and change.
func (e *env) run(name string, in any) (controller.Destination, core.ChangeView) {
	e.t.Helper()
	cv, err := e.apply(name, in)
	if err != nil {
		e.t.Fatalf("%s: %v", name, err)
	}
	if cv.State != core.StateCompleted {
		e.t.Fatalf("%s: state %s, error %+v", name, cv.State, cv.Error)
	}
	var out controller.Destination
	if err := json.Unmarshal(cv.Output, &out); err != nil {
		e.t.Fatalf("%s output %s: %v", name, cv.Output, err)
	}
	return out, cv
}

func (e *env) read(p core.Principal, name string) (json.RawMessage, error) {
	return e.engine.Read(context.Background(), p, ref(name), json.RawMessage(`{}`))
}

func (e *env) list() (controller.DestinationList, json.RawMessage) {
	e.t.Helper()
	raw, err := e.read(admin, "list")
	if err != nil {
		e.t.Fatal(err)
	}
	var out controller.DestinationList
	if err := json.Unmarshal(raw, &out); err != nil {
		e.t.Fatalf("list output %s: %v", raw, err)
	}
	return out, raw
}

func (e *env) secrets(id string) map[string]string {
	e.t.Helper()
	s, err := controller.Secrets(context.Background(), e.db.Read(), coretest.Sealer{}, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// stored is destination id's stored columns, as raw bytes.
func (e *env) stored(id string) []byte {
	e.t.Helper()
	var f, tag, pub string
	var ct []byte
	if err := e.db.Read().QueryRow(`SELECT fields_json, secret_ct, secrets_tag, public_key FROM backups_destinations WHERE id = ?`,
		id).Scan(&f, &ct, &tag, &pub); err != nil {
		e.t.Fatal(err)
	}
	return bytes.Join([][]byte{[]byte(f), ct, []byte(tag), []byte(pub)}, []byte{0})
}

// useOn records a repository of host hostID on destination id.
func (e *env) useOn(hostID, id string) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO core_hosts (id, name, created_at) VALUES (?, ?, ?)`,
			hostID, hostID, t0.Format(time.RFC3339)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO backups_repo_passwords (host_id, destination_id, password_ct) VALUES (?, ?, ?)`,
			hostID, id, []byte("sealed"))
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func wantCode(t *testing.T, label string, err error, code errcode.Code) {
	t.Helper()
	if got := errcode.From(err).Code; err == nil || got != code {
		t.Errorf("%s: error %v (code %q); want code %s", label, err, got, code)
	}
}

// wantField wants an invalid_input refusal with a field error at path.
func wantField(t *testing.T, label string, err error, path string) {
	t.Helper()
	ee := errcode.From(err)
	if err == nil || ee.Code != errcode.InvalidInput {
		t.Errorf("%s: error %v; want invalid_input at %s", label, err, path)
		return
	}
	for _, f := range ee.Fields {
		if f.Path == path {
			return
		}
	}
	t.Errorf("%s: field errors %+v; want one at %s", label, ee.Fields, path)
}

func s3Input(name string) controller.DestinationInput {
	return controller.DestinationInput{Name: name, Kind: controller.KindS3, S3: &controller.S3Input{
		Endpoint: "https://s3.example.com", Bucket: "panel-backups", Prefix: "fleet", Region: "eu-central-1",
		AccessKeyID: "AKIAEXAMPLE", SecretKey: secret}}
}

func updateOf(id string, in controller.DestinationInput) controller.DestinationUpdateInput {
	return controller.DestinationUpdateInput{ID: id, Name: in.Name, Kind: in.Kind, S3: in.S3, B2: in.B2, SFTP: in.SFTP}
}

// knownHosts is a known_hosts line for hosts with a new key.
func knownHosts(t *testing.T, hosts string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return hosts + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp)))
}

func sftpInput(t *testing.T, name string) controller.DestinationInput {
	return controller.DestinationInput{Name: name, Kind: controller.KindSFTP, SFTP: &controller.SFTPInput{
		Host: "backup.example.com", Port: 22, User: "backup", BasePath: "/srv/restic",
		KnownHosts: knownHosts(t, "backup.example.com")}}
}

func TestDestinationPlanNamesThePort(t *testing.T) {
	for port, want := range map[int]string{
		22:   "sftp destination box: sftp:backup@backup.example.com:/srv/restic",
		2222: "sftp destination box: sftp:backup@backup.example.com:/srv/restic (port 2222)",
	} {
		in := sftpInput(t, "box")
		if in.SFTP.Port = port; port != 22 {
			in.SFTP.KnownHosts = knownHosts(t, "[backup.example.com]:2222")
		}
		pv, err := newEnv(t).plan("create", in)
		if err != nil {
			t.Fatal(err)
		}
		if got := pv.Diff[0].Text; got != want {
			t.Errorf("port %d is planned as %q, want %q", port, got, want)
		}
	}
}

func b2Input(name string) controller.DestinationInput {
	return controller.DestinationInput{Name: name, Kind: controller.KindB2, B2: &controller.B2Input{
		Bucket: "panel-backups", Prefix: "fleet", Region: "us-west-004", KeyID: "0012ab", ApplicationKey: secret}}
}

func TestDestinationSecretsWriteOnly(t *testing.T) {
	for _, c := range []struct {
		kind, key, stored string
		input             func(name string) controller.DestinationInput
		set               func(in controller.DestinationInput, v string)
	}{
		{controller.KindS3, controller.SecretS3Key, `"secretKeyStored":true`, s3Input,
			func(in controller.DestinationInput, v string) { in.S3.SecretKey = v }},
		{controller.KindB2, controller.SecretB2Key, `"applicationKeyStored":true`, b2Input,
			func(in controller.DestinationInput, v string) { in.B2.ApplicationKey = v }},
	} {
		t.Run(c.kind, func(t *testing.T) {
			e := newEnv(t)
			shows := func(label string, answer any, stored bool) {
				t.Helper()
				b, err := json.Marshal(answer)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(b, []byte(secret)) || bytes.Contains(b, []byte("N3W-secret")) || stored && !bytes.Contains(b, []byte(c.stored)) {
					t.Errorf("%s answers %s; want %s and no secret", label, b, c.stored)
				}
			}
			pv, err := e.plan("create", c.input("offsite"))
			if err != nil {
				t.Fatal(err)
			}
			shows("the plan of create", pv, false)
			d, cv := e.run("create", c.input("offsite"))
			shows("create", cv.Output, true)
			if d.CredentialsVersion != 1 {
				t.Errorf("create: credentials version %d, want 1", d.CredentialsVersion)
			}
			if bytes.Contains(e.stored(d.ID), []byte(secret)) {
				t.Error("the stored destination holds the secret in the clear")
			}
			if got := e.secrets(d.ID); len(got) != 1 || got[c.key] != secret {
				t.Errorf("sealed secrets %q, want %q alone under %s", got, secret, c.key)
			}
			list, raw := e.list()
			shows("list", raw, true)
			if len(list.Destinations) != 1 {
				t.Errorf("list answers %s; want the destination", raw)
			}

			update := func(v string) controller.DestinationUpdateInput {
				in := c.input("offsite")
				c.set(in, v)
				return updateOf(d.ID, in)
			}
			d, cv = e.run("update", update(""))
			if got := e.secrets(d.ID)[c.key]; got != secret || d.CredentialsVersion != 2 {
				t.Errorf("update without a secret: secret %q, version %d; want %q kept, version 2", got, d.CredentialsVersion, secret)
			}
			shows("update", cv.Output, true)

			d, cv = e.run("update", update("N3W-secret"))
			if got := e.secrets(d.ID)[c.key]; got != "N3W-secret" || d.CredentialsVersion != 3 {
				t.Errorf("update with a secret: secret %q, version %d; want N3W-secret, version 3", got, d.CredentialsVersion)
			}
			shows("update with a secret", cv.Output, true)

			entries, _, err := e.audit.List(context.Background(), core.AuditQuery{})
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) == 0 {
				t.Error("the journal is empty")
			}
			for _, en := range entries {
				shows("the journal", en, false)
			}
		})
	}
}

func TestDestinationValidation(t *testing.T) {
	e := newEnv(t)
	s3 := func(mod func(*controller.S3Input)) controller.DestinationInput {
		in := s3Input("s3")
		mod(in.S3)
		return in
	}
	b2 := func(region string) controller.DestinationInput {
		return controller.DestinationInput{Name: "b2", Kind: controller.KindB2, B2: &controller.B2Input{
			Bucket: "panel-backups", Region: region, KeyID: "0012ab", ApplicationKey: "K001-app-key"}}
	}
	sftp := func(mod func(*controller.SFTPInput)) controller.DestinationInput {
		in := sftpInput(t, "sftp")
		mod(in.SFTP)
		return in
	}
	tests := []struct {
		name string
		in   controller.DestinationInput
		path string // "" when accepted
	}{
		{"s3 http endpoint", s3(func(s *controller.S3Input) { s.Endpoint = "http://x" }), "/s3/endpoint"},
		{"s3 https endpoint", s3(func(s *controller.S3Input) { s.Endpoint = "https://x" }), ""},
		{"s3 endpoint with a path", s3(func(s *controller.S3Input) { s.Endpoint = "https://x/bucket" }), "/s3/endpoint"},
		{"s3 endpoint port out of range", s3(func(s *controller.S3Input) { s.Endpoint = "https://x:99999" }), "/s3/endpoint"},
		{"s3 endpoint quoted host", s3(func(s *controller.S3Input) { s.Endpoint = "https://a'b" }), "/s3/endpoint"},
		{"s3 endpoint ip and port", s3(func(s *controller.S3Input) { s.Endpoint = "https://[2001:db8::1]:9000" }), ""},
		{"s3 prefix up", s3(func(s *controller.S3Input) { s.Prefix = "a/../b" }), "/s3/prefix"},
		{"b2 region", b2("us-west-004"), ""},
		{"b2 bad region", b2("west"), "/b2/region"},
		{"sftp option host", sftp(func(s *controller.SFTPInput) { s.Host = "-oProxy" }), "/sftp/host"},
		{"sftp spaced host", sftp(func(s *controller.SFTPInput) { s.Host = "a b" }), "/sftp/host"},
		{"sftp quoted host", sftp(func(s *controller.SFTPInput) { s.Host = "a'b" }), "/sftp/host"},
		{"sftp host name", sftp(func(*controller.SFTPInput) {}), ""},
		{"sftp address", sftp(func(s *controller.SFTPInput) {
			s.Host, s.KnownHosts = "192.0.2.4", knownHosts(t, "192.0.2.4")
		}), ""},
		{"sftp other port", sftp(func(s *controller.SFTPInput) {
			s.Port, s.KnownHosts = 2222, knownHosts(t, "[backup.example.com]:2222")
		}), ""},
		{"sftp IPv6 address", sftp(func(s *controller.SFTPInput) {
			s.Host, s.KnownHosts = "2001:db8::1", knownHosts(t, "2001:db8::1")
		}), ""},
		{"sftp IPv6 address on another port", sftp(func(s *controller.SFTPInput) {
			s.Host, s.Port, s.KnownHosts = "2001:db8::1", 2222, knownHosts(t, "[2001:db8::1]:2222")
		}), ""},
		// ssh shortens an address before it looks for it in known_hosts.
		{"known_hosts of a long address's short form", sftp(func(s *controller.SFTPInput) {
			s.Host, s.KnownHosts = "2001:DB8:0:0::1", knownHosts(t, "2001:db8::1")
		}), ""},
		{"known_hosts of a long address", sftp(func(s *controller.SFTPInput) {
			s.Host, s.KnownHosts = "2001:DB8:0:0::1", knownHosts(t, "2001:DB8:0:0::1")
		}), "/sftp/knownHosts"},
		{"known_hosts of a bracketed address", sftp(func(s *controller.SFTPInput) {
			s.Host, s.KnownHosts = "2001:db8::1", knownHosts(t, "[2001:db8::1]")
		}), "/sftp/knownHosts"},
		{"sftp address with a zone", sftp(func(s *controller.SFTPInput) { s.Host = "fe80::1%eth0" }), "/sftp/host"},
		{"sftp upper case user", sftp(func(s *controller.SFTPInput) { s.User = "Root" }), "/sftp/user"},
		{"sftp relative base", sftp(func(s *controller.SFTPInput) { s.BasePath = "relative" }), "/sftp/basePath"},
		{"sftp unclean base", sftp(func(s *controller.SFTPInput) { s.BasePath = "/a/../b" }), "/sftp/basePath"},
		{"sftp spaced base", sftp(func(s *controller.SFTPInput) { s.BasePath = "/a b" }), "/sftp/basePath"},
		{"known_hosts of another host", sftp(func(s *controller.SFTPInput) { s.KnownHosts = knownHosts(t, "other.example.com") }),
			"/sftp/knownHosts"},
		{"known_hosts off port", sftp(func(s *controller.SFTPInput) { s.Port = 2222 }), "/sftp/knownHosts"},
		{"not a key line", sftp(func(s *controller.SFTPInput) { s.KnownHosts = "backup.example.com not-a-key" }), "/sftp/knownHosts"},
		{"two lines", sftp(func(s *controller.SFTPInput) { s.KnownHosts += "\n" + s.KnownHosts }), "/sftp/knownHosts"},
		{"revoked marker", sftp(func(s *controller.SFTPInput) { s.KnownHosts = "@revoked " + s.KnownHosts }), "/sftp/knownHosts"},
		{"two kinds", controller.DestinationInput{Name: "x", Kind: controller.KindS3, S3: s3Input("x").S3,
			B2: b2("us-west-004").B2}, "/b2"},
		{"no secret", s3(func(s *controller.S3Input) { s.SecretKey = "" }), "/s3/secretKey"},
	}
	for _, tt := range tests {
		_, err := e.plan("create", tt.in)
		if tt.path == "" {
			if err != nil {
				t.Errorf("%s: refused: %v", tt.name, err)
			}
			continue
		}
		wantField(t, tt.name, err, tt.path)
	}
}

// An IPv6 address has many spellings. The destination keeps the one ssh
// looks for in known_hosts, so another spelling of it is no new location.
func TestDestinationKeepsTheShortAddress(t *testing.T) {
	e := newEnv(t)
	in := sftpInput(t, "box")
	in.SFTP.Host, in.SFTP.KnownHosts = "2001:DB8:0:0::1", knownHosts(t, "2001:db8::1")
	d, _ := e.run("create", in)
	if d.SFTP.Host != "2001:db8::1" || d.Location != "sftp://backup@[2001:db8::1]//srv/restic" {
		t.Errorf("host %s, location %s; want 2001:db8::1, sftp://backup@[2001:db8::1]//srv/restic", d.SFTP.Host, d.Location)
	}
	e.useOn("h1", d.ID)
	in.SFTP.Host = "2001:0db8::0001"
	if _, err := e.plan("update", updateOf(d.ID, in)); err != nil {
		t.Errorf("an update that spells the address of a used destination otherwise: %v", err)
	}
}

// Told that the known_hosts line must name the host as [2001:db8::1], an admin
// would change a line that is right.
func TestDestinationHostInBrackets(t *testing.T) {
	in := sftpInput(t, "box")
	in.SFTP.Host, in.SFTP.KnownHosts = "[2001:db8::1]", knownHosts(t, "2001:db8::1")
	_, err := newEnv(t).plan("create", in)
	if fs := errcode.From(err).Fields; len(fs) != 1 || fs[0].Path != "/sftp/host" {
		t.Errorf("a host in brackets is refused with %+v, want the host alone", fs)
	}
}

func TestDestinationSFTPKey(t *testing.T) {
	e := newEnv(t)
	d, cv := e.run("create", sftpInput(t, "storage box"))
	if d.SFTP == nil || !strings.HasPrefix(d.SFTP.PublicKey, "ssh-ed25519 ") {
		t.Fatalf("create answers %s; want an ssh-ed25519 public key", cv.Output)
	}
	check := func(label, public string) string {
		t.Helper()
		priv := e.secrets(d.ID)[controller.SecretSSHKey]
		signer, err := ssh.ParsePrivateKey([]byte(priv))
		if err != nil {
			t.Fatalf("%s: the sealed private key does not parse: %v", label, err)
		}
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(public))
		if err != nil {
			t.Fatalf("%s: public key %q: %v", label, public, err)
		}
		if !bytes.Equal(signer.PublicKey().Marshal(), pub.Marshal()) {
			t.Errorf("%s: the sealed private key does not match the public key", label)
		}
		if bytes.Contains(e.stored(d.ID), []byte(priv)) || bytes.Contains(cv.Output, []byte("PRIVATE KEY")) {
			t.Errorf("%s: the private key is stored or answered in the clear", label)
		}
		return priv
	}
	first := check("create", d.SFTP.PublicKey)

	same := updateOf(d.ID, sftpInput(t, "storage box"))
	d2, _ := e.run("update", same)
	if d2.SFTP.PublicKey != d.SFTP.PublicKey || e.secrets(d.ID)[controller.SecretSSHKey] != first {
		t.Error("an update without newKeyPair changed the key pair")
	}

	renew := updateOf(d.ID, sftpInput(t, "storage box"))
	renew.NewKeyPair = true
	d3, cv3 := e.run("update", renew)
	cv = cv3
	if d3.SFTP.PublicKey == d.SFTP.PublicKey || !strings.HasPrefix(d3.SFTP.PublicKey, "ssh-ed25519 ") {
		t.Errorf("newKeyPair answers public key %q; want a new ssh-ed25519 key", d3.SFTP.PublicKey)
	}
	if check("newKeyPair", d3.SFTP.PublicKey) == first {
		t.Error("newKeyPair kept the private key")
	}

	s3 := updateOf(d.ID, s3Input("storage box"))
	s3.NewKeyPair = true
	_, err := e.plan("update", s3)
	wantField(t, "newKeyPair on s3", err, "/newKeyPair")
}

func TestDestinationInUse(t *testing.T) {
	e := newEnv(t)
	d, _ := e.run("create", s3Input("offsite"))
	e.useOn("h1", d.ID)
	moves := map[string]func(*controller.DestinationUpdateInput){
		"kind": func(u *controller.DestinationUpdateInput) {
			u.Kind, u.S3, u.B2 = controller.KindB2, nil, &controller.B2Input{Bucket: "panel-backups", Region: "us-west-004",
				KeyID: "0012ab", ApplicationKey: "K001-app-key"}
		},
		"endpoint": func(u *controller.DestinationUpdateInput) { u.S3.Endpoint = "https://s3.other.example.com" },
		"bucket":   func(u *controller.DestinationUpdateInput) { u.S3.Bucket = "other-bucket" },
		"prefix":   func(u *controller.DestinationUpdateInput) { u.S3.Prefix = "other" },
		"region":   func(u *controller.DestinationUpdateInput) { u.S3.Region = "us-east-1" },
	}
	for name, move := range moves {
		u := updateOf(d.ID, s3Input("offsite"))
		move(&u)
		_, err := e.plan("update", u)
		wantCode(t, "update of "+name, err, errcode.BackupsDestinationInUse)
	}

	f := sftpInput(t, "box")
	box, _ := e.run("create", f)
	e.useOn("h1", box.ID)
	for name, move := range map[string]func(*controller.SFTPInput){
		"host": func(s *controller.SFTPInput) {
			s.Host, s.KnownHosts = "backup2.example.com", knownHosts(t, "backup2.example.com")
		},
		"port":      func(s *controller.SFTPInput) { s.Port, s.KnownHosts = 2222, knownHosts(t, "[backup.example.com]:2222") },
		"base path": func(s *controller.SFTPInput) { s.BasePath = "/srv/other" },
	} {
		in := sftpInput(t, "box")
		in.SFTP.KnownHosts = f.SFTP.KnownHosts
		move(in.SFTP)
		_, err := e.plan("update", updateOf(box.ID, in))
		wantCode(t, "update of the sftp "+name, err, errcode.BackupsDestinationInUse)
	}

	creds := updateOf(d.ID, s3Input("offsite"))
	creds.S3.AccessKeyID, creds.S3.SecretKey = "AKIANEW", "N3W-secret"
	if got, _ := e.run("update", creds); got.CredentialsVersion != 2 || len(got.Hosts) != 1 || got.Hosts[0] != "h1" {
		t.Errorf("credentials update answers version %d, hosts %v; want 2, [h1]", got.CredentialsVersion, got.Hosts)
	}

	_, err := e.plan("delete", controller.IDInput{ID: d.ID})
	wantCode(t, "delete in use", err, errcode.BackupsDestinationInUse)
	if err == nil || !strings.Contains(err.Error(), "h1") {
		t.Errorf("delete in use: %v; want h1 named", err)
	}

	free, _ := e.run("create", s3Input("spare"))
	pv, err := e.plan("delete", controller.IDInput{ID: free.ID})
	if err != nil {
		t.Fatal(err)
	}
	if pv.Confirmation != "spare" {
		t.Errorf("delete asks for the phrase %q, want spare", pv.Confirmation)
	}
	if _, err := e.engine.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{Confirmation: "wrong"}); err == nil {
		t.Error("delete applied with a wrong phrase")
	}
	e.run("delete", controller.IDInput{ID: free.ID})
	if list, _ := e.list(); len(list.Destinations) != 2 {
		t.Errorf("after delete %d destinations, want 2", len(list.Destinations))
	}
}

// undo undoes change id and waits until it is no longer undoing.
func (e *env) undo(id string) core.ChangeView {
	e.t.Helper()
	if _, err := e.engine.Undo(context.Background(), admin, id, nil); err != nil {
		e.t.Fatalf("undo %s: %v", id, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		v, err := e.engine.Change(context.Background(), id)
		if err != nil {
			e.t.Fatal(err)
		}
		if v.State != core.StateUndoing {
			return v
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("change %s is still undoing", id)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDestinationUndo(t *testing.T) {
	e := newEnv(t)
	d, cv := e.run("create", s3Input("offsite"))
	if v := e.undo(cv.ID); v.State != core.StateReverted {
		t.Fatalf("undo of create ended %s, error %+v", v.State, v.Error)
	}
	if list, _ := e.list(); len(list.Destinations) != 0 {
		t.Errorf("after the undo of create the list holds %+v", list.Destinations)
	}

	d, _ = e.run("create", s3Input("offsite"))
	u := updateOf(d.ID, s3Input("archive"))
	u.S3.Region, u.S3.SecretKey = "us-east-1", "N3W-secret"
	_, cv = e.run("update", u)
	if v := e.undo(cv.ID); v.State != core.StateReverted {
		t.Fatalf("undo of update ended %s, error %+v", v.State, v.Error)
	}
	list, _ := e.list()
	if len(list.Destinations) != 1 {
		t.Fatalf("after the undo of update the list holds %+v", list.Destinations)
	}
	got := list.Destinations[0]
	if got.Name != "offsite" || got.S3.Region != "eu-central-1" || got.CredentialsVersion != 3 {
		t.Errorf("after the undo of update: name %s, region %s, version %d; want offsite, eu-central-1, 3",
			got.Name, got.S3.Region, got.CredentialsVersion)
	}
	if s := e.secrets(d.ID)[controller.SecretS3Key]; s != secret {
		t.Errorf("after the undo of update the secret key is %q, want %q", s, secret)
	}

	// A later destination change closes an earlier one's undo.
	u2 := updateOf(d.ID, s3Input("offsite"))
	u2.S3.SecretKey = "first"
	_, first := e.run("update", u2)
	u2.S3.SecretKey = "second"
	e.run("update", u2)
	_, err := e.engine.Undo(context.Background(), admin, first.ID, nil)
	wantCode(t, "undo of an update a later one followed", err, errcode.UndoConflict)
	if s := e.secrets(d.ID)[controller.SecretS3Key]; s != "second" {
		t.Errorf("a refused undo left the secret key %q, want second", s)
	}
}

func TestDestinationNamesScope(t *testing.T) {
	e := newEnv(t)
	d, _ := e.run("create", s3Input("offsite"))
	hostAdmin := core.Principal{Actor: "user:m", UserID: "m",
		Access: core.Access{Hosts: map[string]core.Scope{"h1": core.ScopeAdmin, "h2": core.ScopeRead}}}
	viewer := core.Principal{Actor: "user:v", UserID: "v", Scope: core.ScopeRead,
		Access: core.Access{Fleet: true, All: core.ScopeRead}}

	raw, err := e.read(hostAdmin, "names")
	if err != nil {
		t.Fatalf("names for a host admin: %v", err)
	}
	var names []map[string]any
	var doc struct {
		Destinations json.RawMessage `json:"destinations"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(doc.Destinations, &names); err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 {
		t.Fatalf("names answers %s; want one destination", raw)
	}
	keys := []string{}
	for k := range names[0] {
		keys = append(keys, k)
	}
	if len(keys) != 4 || names[0]["id"] != d.ID || names[0]["name"] != "offsite" || names[0]["kind"] != "s3" ||
		names[0]["credentialsVersion"] != float64(1) {
		t.Errorf("names answers %s; want only id, name, kind and credentialsVersion", raw)
	}
	_, err = e.read(hostAdmin, "list")
	wantCode(t, "list for a host admin", err, errcode.Forbidden)
	for _, name := range []string{"names", "list"} {
		_, err := e.read(viewer, name)
		wantCode(t, name+" for a viewer", err, errcode.Forbidden)
	}
}
