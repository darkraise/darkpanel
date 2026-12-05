package users

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

func a3Half(r *rig) {
	r.answer(platform.UseraddPath, platform.LoginUseradd("carol", "/bin/bash"), "", func() {
		r.files[passwdFile] += "carol:x:1003:1003::/home/carol:/bin/bash\n"
		r.files[shadowFile] += "carol:!:20418:0:99999:7:::\n"
	})
}

func a3Run(t *testing.T, r *rig, in CreateInput) (error, string) {
	t.Helper()
	var logs bytes.Buffer
	env := r.env(adminP)
	env.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	_, err := createHandler{m: r.module()}.Apply(context.Background(), env, in)
	if err == nil {
		t.Fatal("create succeeded; want an error from the failing step")
	}
	return err, logs.String()
}

func a3Warns(logs string) []string {
	var out []string
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "level=WARN") {
			out = append(out, line)
		}
	}
	return out
}

func TestA3_CommandStepFailureKeepsOutputOut(t *testing.T) {
	const marker = "QA-STDERR-MARKER-91"
	for _, c := range []struct {
		step string
		in   CreateInput
		fail func(r *rig)
	}{
		{"sudo", CreateInput{Name: "carol", Sudo: true}, func(r *rig) {
			r.answers[key(platform.GpasswdPath, platform.GpasswdSudo("carol", true))] = core.CmdResult{ExitCode: 3, Stderr: []byte("gpasswd: " + marker)}
		}},
		{"password", CreateInput{Name: "carol", Password: "abcdefgh1"}, func(r *rig) {
			r.answers[key(platform.ChpasswdPath, platform.Chpasswd())] = core.CmdResult{ExitCode: 3, Stderr: []byte("chpasswd: " + marker)}
		}},
	} {
		t.Run(c.step, func(t *testing.T) {
			r := newRig(t)
			a3Half(r)
			c.fail(r)
			err, logs := a3Run(t, r, c.in)
			want := "carol was created, but setting its " + c.step + " failed. Finish it from the user's page, or delete it"
			e := errcode.From(err)
			if e.Code != errcode.Unavailable {
				t.Errorf("code = %s, want unavailable", e.Code)
			}
			if e.Detail != want {
				t.Errorf("detail = %q, want %q", e.Detail, want)
			}
			if strings.Contains(err.Error(), marker) || strings.Contains(e.Detail, marker) || strings.Contains(logs, marker) {
				t.Errorf("the marker reached the error %q, its detail or the log:\n%s", err, logs)
			}
			warns := a3Warns(logs)
			if len(warns) != 1 {
				t.Fatalf("Warn lines = %q, want exactly one", warns)
			}
			for _, want := range []string{"account=carol", "step=" + c.step, "exitCode=3"} {
				if !strings.Contains(warns[0], want) {
					t.Errorf("the Warn line %q lacks %q", warns[0], want)
				}
			}
			if strings.Contains(warns[0], "error=") {
				t.Errorf("the Warn line %q logs an error attribute; want the exit code alone", warns[0])
			}
		})
	}
}

func TestA3_KeysStepRefusalKeepsItsDetail(t *testing.T) {
	r := newRig(t)
	a3Half(r)
	refusal := errors.New("platform: /home/carol/.ssh/authorized_keys is a symbolic link")
	r.homeErr["carol"] = errors.Join(refusal, platform.ErrHomePolicy)
	err, _ := a3Run(t, r, CreateInput{Name: "carol", Keys: []string{ed25519Line(t, "one@host")}})
	e := errcode.From(err)
	if !strings.Contains(e.Detail, "is a symbolic link") || !strings.Contains(e.Detail, "carol was created, but setting its keys failed") {
		t.Errorf("detail %q does not keep the home file refusal", e.Detail)
	}
}

func TestA3_KeysStepIOErrorReturnsFixedText(t *testing.T) {
	r := newRig(t)
	a3Half(r)
	r.homeErr["carol"] = errors.New("platform: write /home/carol/.ssh/authorized_keys: input/output error")
	err, _ := a3Run(t, r, CreateInput{Name: "carol", Keys: []string{ed25519Line(t, "one@host")}})
	want := "carol was created, but setting its keys failed. Finish it from the user's page, or delete it"
	if e := errcode.From(err); e.Detail != want || e.Code != errcode.Unavailable {
		t.Errorf("got %s %q, want unavailable %q", e.Code, e.Detail, want)
	}
}

func TestA3_TypedStepErrorKeepsCodeAndDetail(t *testing.T) {
	r := newRig(t)
	a3Half(r)
	r.homeErr["carol"] = errcode.New(errcode.InvalidInput, "no account named x")
	err, _ := a3Run(t, r, CreateInput{Name: "carol", Keys: []string{ed25519Line(t, "one@host")}})
	e := errcode.From(err)
	if e.Code != errcode.InvalidInput || !strings.Contains(e.Detail, "no account named x") {
		t.Errorf("got %s %q, want invalid_input holding the typed detail", e.Code, e.Detail)
	}
}
