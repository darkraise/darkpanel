package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/platform"
)

// m12Runner answers systemd-analyze as calendarAnswer does, restic's
// config as present and its reads as empty, writing them as stdout.
type m12Runner struct{}

func (m12Runner) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if cmd.Path == platform.SystemdAnalyzePath {
		return calendarAnswer(cmd)
	}
	return core.CmdResult{Stdout: []byte("{}")}, nil
}

func (m12Runner) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("m12Runner: Stream")
}

func (m12Runner) Pipe(_ context.Context, cmd core.Cmd, _ io.Reader, stdout io.Writer) error {
	if len(cmd.Args) > 0 && cmd.Args[0] == "snapshots" {
		_, err := io.WriteString(stdout, "[]\n")
		return err
	}
	return nil
}

// TestM12NoSecretsAnywhere holds repository D1's real sealed password and
// destination secret key, and seeds a new secret key through a credentials
// push, then runs every read for each role and every plan, and checks that
// no value comes back in an answer, a plan, a change, an error, the journal
// or the log (M12 A3, A7). backups.repo.reveal, the one way the password
// comes back, is left out.
func TestM12NoSecretsAnywhere(t *testing.T) {
	ctx := context.Background()
	r := newRunRig(t)
	var log bytes.Buffer
	journal := &coretest.MemJournal{}
	env := r.env(agentAdmin)
	env.Exec = m12Runner{}
	env.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	reg, err := core.NewRegistry(r.m)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: journal, Redact: schema.Redact,
		Base: env, ModuleUnits: func(string) core.Units { return r.units },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	r.engine = engine

	const newSecret = "S3CRET-rotated-key-77"
	secrets := []string{repoPassword, repoSecret, newSecret}
	var seen []any
	keep := func(v any, err error) {
		seen = append(seen, v)
		if err != nil {
			seen = append(seen, err.Error(), errcode.From(err))
		}
	}
	act := func(p core.Principal, name string, in any) (core.PlanView, error) {
		t.Helper()
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		return engine.Plan(ctx, p, core.ActionRef{Name: ID + "." + name, Version: 1}, raw, core.PlanOptions{})
	}

	target := s3Target()
	target.AccessKeyID = "AKIA2"
	pusher := rigPrincipal("credentials")
	pv, err := act(pusher, "repo.credentials", CredentialsInput{Destination: "D1", Target: target, CredentialsVersion: 2, Secret: newSecret})
	if err != nil {
		t.Fatalf("plan the credentials push: %v", err)
	}
	cv, err := engine.Apply(ctx, pusher, pv.PlanID, core.ApplyOptions{})
	if err != nil || cv.State != core.StateCompleted {
		t.Fatalf("the credentials push: %+v, %v", cv, err)
	}
	keep(pv, nil)
	keep(cv, nil)
	keep(r.apply("create", validPlan("nightly")), nil)

	reads := []struct {
		name string
		in   any
	}{
		{"repo.list", struct{}{}},
		{"plan.list", struct{}{}},
		{"run.list", RunListInput{}},
		{"snapshot.list", SnapshotListInput{Repo: "D1"}},
		{"snapshot.ls", SnapshotLsInput{Repo: "D1", Snapshot: "0123abcd"}},
		{"restore.list", struct{}{}},
	}
	answered := 0
	for _, p := range []core.Principal{viewer, {Actor: "user:u4", UserID: "u4", Scope: core.ScopeOperate, Source: "test"}, agentAdmin} {
		for _, rd := range reads {
			in, err := json.Marshal(rd.in)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := engine.Read(ctx, p, core.ActionRef{Name: ID + "." + rd.name, Version: 1}, in)
			if err == nil {
				answered++
			}
			keep(string(raw), err)
		}
	}
	if answered != 3*len(reads) {
		t.Errorf("%d of %d reads answered", answered, 3*len(reads))
	}

	plans := []struct {
		name string
		in   any
	}{
		{"repo.forget", RepoInput{Destination: "D1"}},
		{"plan.create", validPlan("weekly")},
		{"plan.update", validPlan("nightly")},
		{"plan.disable", SlugInput{Slug: "nightly"}},
		{"plan.enable", SlugInput{Slug: "nightly"}},
		{"plan.run", SlugInput{Slug: "nightly"}},
		{"plan.delete", SlugInput{Slug: "nightly"}},
		{"restore.copy", RestoreCopyInput{Repo: "D1", Snapshot: "0123abcd"}},
		{"restore.inplace", RestoreInplaceInput{Repo: "D1", Snapshot: "0123abcd", Kind: "files", Paths: []string{"/srv"}}},
		{"restore.delete", RestoreDeleteInput{ID: "r1"}},
	}
	planned := 0
	for _, pl := range plans {
		pv, err := act(agentAdmin, pl.name, pl.in)
		if err == nil {
			planned++
		}
		keep(pv, err)
	}
	pv, err = act(pusher, "repo.credentials", CredentialsInput{Destination: "D1", Target: target, CredentialsVersion: 3, Secret: newSecret})
	keep(pv, err)
	if planned < len(plans)/2 {
		t.Errorf("%d of %d plans succeeded; the sweep reads too few", planned, len(plans))
	}

	seen = append(seen, log.String())
	b, err := json.Marshal(seen)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := json.Marshal(journal.Entries())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets {
		if strings.Contains(string(b), s) {
			t.Errorf("an answer, plan, change, error or the log holds the secret %q", s)
		}
		if strings.Contains(string(entries), s) {
			t.Errorf("the journal holds the secret %q", s)
		}
	}
}
