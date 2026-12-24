package audit

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/stacks"
)

// m12Entry is the journal entry the agent or controller engine records for
// a change of action with input: the input redacted by the action's input
// type, as the lifecycle engine's Redact does.
func m12Entry(t *testing.T, reg *core.Registry, seq int64, actor, action, input, result, code string) core.JournalEntry {
	t.Helper()
	def, ok := reg.Action(core.ActionRef{Name: action, Version: 1})
	if !ok {
		t.Fatalf("%s is not registered", action)
	}
	source := "192.0.2.1"
	if strings.HasPrefix(actor, "system:") {
		source = ""
	}
	return core.JournalEntry{Seq: seq, At: t0.Add(time.Duration(seq) * time.Second), Actor: actor, Action: action, Version: 1,
		Phase: "apply", ChangeID: fmt.Sprintf("c%d-%s", seq, action), Input: schema.Redact(def.InputType, json.RawMessage(input)),
		Result: result, ErrorCode: code, Source: source}
}

func m12Registry(t *testing.T) *core.Registry {
	t.Helper()
	reg, err := core.NewRegistry(backups.Module(), databases.Module(backups.PlansOf), stacks.Module(), docker.Module())
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// m12Ingest ingests entries as host h1's journal, with every notification
// recorded, and answers h1's audit rows.
func m12Ingest(t *testing.T, entries []core.JournalEntry) (*ingestEnv, []core.AuditEntry, *recordingNotifier) {
	t.Helper()
	e := newIngestEnv(t)
	n := &recordingNotifier{}
	e.ingester = NewIngester(IngesterConfig{Store: e.store, Agents: e.hosts, Clock: e.clock, Log: slog.New(slog.DiscardHandler), Notifier: n})
	m := e.host(t, "h1")
	m.mu.Lock()
	m.entries = append(m.entries, entries...)
	m.mu.Unlock()
	if err := e.ingester.IngestHost(context.Background(), "h1"); err != nil {
		t.Fatal(err)
	}
	rows, _, err := e.store.List(context.Background(), core.AuditQuery{HostID: "h1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(entries) {
		t.Fatalf("h1 has %d audit rows, want %d", len(rows), len(entries))
	}
	return e, rows, n
}

// TestM12NoSecretsAnywhere ingests the journal entries of M12 changes that
// carry secrets in their input, applied and failed, as the agent records
// them, and records the controller's own entries of the destination and
// adoption actions, and checks that no value reaches an audit row or a
// notification (M12 A3, A7).
func TestM12NoSecretsAnywhere(t *testing.T) {
	reg := m12Registry(t)
	//nolint:gosec // G101: made-up values for the leak check, not credentials
	const (
		envValue   = "s3cr3t$env-value"
		httpsUser  = "deploy-bot-7"
		httpsToken = "ghp_t0kenT0kenT0ken"
		repoPass   = "pw-0123456789abcdefghijklmnop"
		destSecret = "S3CRET-access-key"
		newSecret  = "S3CRET-rotated-key-77"
		appKey     = "K005-application-key"
		pasted     = "pasted-kit-password-42"
	)
	secrets := []string{envValue, httpsUser, httpsToken, repoPass, destSecret, newSecret, appKey, pasted}
	setSecrets := `{"name":"shop","env":{"API_KEY":"` + envValue + `"},"httpsUser":"` + httpsUser + `","httpsToken":"` + httpsToken + `"}`
	attach := `{"destination":"D1","destinationName":"offsite","target":{"kind":"s3","endpoint":"https://minio:9000","bucket":"b"},` +
		`"location":"s3:https://minio:9000/b/web-1","credentialsVersion":1,"password":"` + repoPass + `","secret":"` + destSecret + `"}`
	push := `{"destination":"D1","target":{"kind":"s3","endpoint":"https://minio:9000","bucket":"b"},"credentialsVersion":2,"secret":"` + newSecret + `"}`
	agent := []core.JournalEntry{
		m12Entry(t, reg, 1, "user:u1", "stacks.stack.set-secrets", setSecrets, "ok", ""),
		m12Entry(t, reg, 2, "user:u1", "stacks.stack.set-secrets", setSecrets, "error", "core.apply_failed"),
		m12Entry(t, reg, 3, "user:u1", "backups.repo.attach", attach, "ok", ""),
		m12Entry(t, reg, 4, "user:u1", "backups.repo.attach", attach, "error", "backups.repo_exists"),
		m12Entry(t, reg, 5, core.ActorBackupCredentials, "backups.repo.credentials", push, "ok", ""),
		m12Entry(t, reg, 6, core.ActorBackupCredentials, "backups.repo.credentials", push, "error", "core.apply_failed"),
	}
	e, rows, n := m12Ingest(t, agent)

	controller := []core.JournalEntry{
		m12Entry(t, reg, 0, "user:u1", "backups.destination.create",
			`{"name":"offsite","kind":"s3","s3":{"endpoint":"https://minio:9000","bucket":"b","accessKeyId":"AKIA1","secretKey":"`+destSecret+`"}}`, "ok", ""),
		m12Entry(t, reg, 0, "user:u1", "backups.destination.update",
			`{"id":"D2","name":"cold","kind":"b2","b2":{"bucket":"c","keyId":"k1","applicationKey":"`+appKey+`"}}`, "error", "core.apply_failed"),
		m12Entry(t, reg, 0, "user:u1", "backups.repo.adopt", `{"hostId":"h1","destination":"D1","password":"`+pasted+`"}`, "ok", ""),
		m12Entry(t, reg, 0, "user:u1", "backups.repo.store",
			`{"hostId":"h1","destination":"D1","location":"s3:https://minio:9000/b/web-1","credentialsVersion":1,"password":"`+repoPass+`"}`, "ok", ""),
	}
	ctx := context.Background()
	if err := e.db.Write(ctx, func(tx *sql.Tx) error {
		for _, en := range controller {
			if err := e.store.Append(ctx, tx, en); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	all, _, err := e.store.List(ctx, core.AuditQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(agent)+len(controller) {
		t.Fatalf("the audit holds %d rows, want %d", len(all), len(agent)+len(controller))
	}
	if len(n.events) == 0 {
		t.Fatal("no notification was recorded for the failed changes")
	}
	var dump bytes.Buffer
	for _, v := range []any{rows, all, n.events} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		dump.Write(b)
	}
	for _, s := range secrets {
		if strings.Contains(dump.String(), s) {
			t.Errorf("an audit row or a notification holds the secret %q", s)
		}
	}
}

// TestM12AuditActors: an automatic deploy and an automatic update, each
// succeeded and failed, appear in the audit under their system actors with
// host, action and outcome (M12 A63). That the poll and image-check
// services plan as these actors is held by the stacks and docker
// controller service tests.
func TestM12AuditActors(t *testing.T) {
	reg := m12Registry(t)
	deploy := `{"name":"shop","commit":"` + strings.Repeat("c1", 20) + `"}`
	entries := []core.JournalEntry{
		m12Entry(t, reg, 1, core.ActorAutoDeploy, "stacks.stack.deploy", deploy, "ok", ""),
		m12Entry(t, reg, 2, core.ActorAutoDeploy, "stacks.stack.deploy", deploy, "error", "docker.compose_failed"),
		m12Entry(t, reg, 3, core.ActorAutoUpdate, "docker.compose.update", `{"project":"web","autoDigest":"sha256:ab"}`, "ok", ""),
		m12Entry(t, reg, 4, core.ActorAutoUpdate, "databases.instance.update", `{"name":"pg1","autoDigest":"sha256:cd"}`, "error", "docker.compose_failed"),
		m12Entry(t, reg, 5, core.ActorAutoUpdate, "stacks.stack.update", `{"name":"shop","autoDigest":"sha256:ef"}`, "ok", ""),
	}
	e, rows, n := m12Ingest(t, entries)
	type row struct{ actor, host, action, result, code string }
	got := map[int64]row{}
	for _, r := range rows {
		got[r.Seq] = row{r.Actor, r.HostID, r.Action, r.Result, r.ErrorCode}
	}
	for _, en := range entries {
		want := row{en.Actor, "h1", en.Action, en.Result, en.ErrorCode}
		if got[en.Seq] != want {
			t.Errorf("audit row %d = %+v, want %+v", en.Seq, got[en.Seq], want)
		}
	}
	for actor, want := range map[string]int{core.ActorAutoDeploy: 2, core.ActorAutoUpdate: 3} {
		byActor, _, err := e.store.List(context.Background(), core.AuditQuery{Actor: actor})
		if err != nil {
			t.Fatal(err)
		}
		if len(byActor) != want {
			t.Errorf("the audit filtered by %s holds %d rows, want %d", actor, len(byActor), want)
		}
	}
	// Their failures are announced as their own kinds, not as change.failed.
	var kinds []string
	for _, ev := range n.events {
		kinds = append(kinds, ev.Kind+" "+ev.Facts.Subject)
	}
	if want := []string{core.NotifyStackDeployFailed + " shop", core.NotifyImageAutoUpdateFailed + " pg1"}; !slices.Equal(kinds, want) {
		t.Errorf("automatic changes emitted %q, want %q", kinds, want)
	}
}
