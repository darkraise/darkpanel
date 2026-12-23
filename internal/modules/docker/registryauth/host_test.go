package registryauth

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func TestRegistryRows(t *testing.T) {
	r := newRig(t)
	p := r.process()
	ctx := t.Context()
	if got, err := p.Get(ctx, "ghcr.io"); got != nil || err != nil {
		t.Errorf("Get without a sign-in = %v, %v", got, err)
	}
	quay := login("quay.io", Unchecked)
	quay.SetAt, quay.StateAt = rigStart, rigStart.Add(time.Second)
	quay.AskedAt, quay.UsableSince = rigStart.Add(2*time.Second), rigStart.Add(3*time.Second+time.Nanosecond)
	p.put(t, quay, login("ghcr.io", Accepted))
	if got, err := p.Get(ctx, "quay.io"); err != nil || got == nil || *got != quay {
		t.Errorf("Get = %+v, %v; want %+v", got, err, quay)
	}
	list, err := p.List(ctx)
	ok(t, err)
	bare := quay
	bare.Password = ""
	if len(list) != 2 || list[0].Registry != "ghcr.io" || list[1] != bare {
		t.Errorf("List = %+v, want both by registry and without a password", list)
	}
	if text := fmt.Sprintf("%v %+v", list[0], quay); strings.Contains(text, "pw of") {
		t.Errorf("a sign-in prints as %s", text)
	}

	// The password is sealed for its registry.
	var sealed []byte
	ok(t, p.env.DB.Read().QueryRow("SELECT password_ct FROM docker_registry_logins WHERE registry = 'quay.io'").Scan(&sealed))
	if plain, err := p.env.Sealer.Open("docker_registry_logins.password_ct.quay.io", sealed); err != nil || string(plain) != quay.Password {
		t.Errorf("the row opens as %q, %v", plain, err)
	}

	replaced := login("quay.io", Accepted)
	replaced.Password, replaced.Tag = "another", "t2"
	p.put(t, replaced)
	if got, err := p.Get(ctx, "quay.io"); err != nil || *got != replaced {
		t.Errorf("after a new sign-in Get = %+v, %v", got, err)
	}
}

// An unreadable sign-in says whose it was, and cannot be stored as if it held a
// password.
func TestRegistryUnreadable(t *testing.T) {
	p := newRig(t).process()
	ctx := t.Context()
	p.put(t, login("ghcr.io", Accepted))
	p.spoil(t, "ghcr.io")
	l, err := p.Get(ctx, "ghcr.io")
	ok(t, err)
	want := login("ghcr.io", Unreadable)
	want.Password = ""
	if *l != want {
		t.Errorf("Get = %+v, want %+v", *l, want)
	}
	if err := p.Put(ctx, *l); !core.IsDefinite(err) || !strings.Contains(err.Error(), "ghcr.io") {
		t.Errorf("Put = %v, want a definite refusal that names the registry", err)
	}
	if now, err := p.Get(ctx, "ghcr.io"); err != nil || *now != want {
		t.Errorf("after the refusal the row is %+v, %v", now, err)
	}
	p.put(t, login("ghcr.io", Accepted))
	if got := p.states(t); got["ghcr.io"] != Accepted {
		t.Errorf("states %v, want the new sign-in in its place", got)
	}
}

func TestRegistryLimit(t *testing.T) {
	p := newRig(t).process()
	for i := range Max {
		p.put(t, login(fmt.Sprintf("r%d.example", i), Accepted))
	}
	err := p.Put(t.Context(), login("ghcr.io", Accepted))
	e := errcode.From(err)
	if e.Code != errcode.InvalidInput || !core.IsDefinite(err) || len(e.Fields) != 1 || e.Fields[0].Path != "/registry" ||
		e.Fields[0].Message != "this host holds 20 sign-ins, the most it keeps; remove one first" {
		t.Errorf("the 21st sign-in: %v with fields %+v", err, e.Fields)
	}
	p.put(t, login("r3.example", Refused))
	if got := p.states(t); len(got) != Max || got["r3.example"] != Refused {
		t.Errorf("states %v, want 20 with one of them replaced", got)
	}
}

// A change of a sign-in has the images of its registry checked again, and no
// others.
func TestRegistryMarksDue(t *testing.T) {
	r := newRig(t)
	p := r.process()
	ctx := t.Context()
	reset := func() {
		t.Helper()
		p.exec(t, "DELETE FROM docker_image_checks")
		for ref, status := range map[string]string{"ghcr.io/acme/app:1": "unknown", "ghcr.io/acme/web:2": "current", "ghcr.io/acme/old:1@sha256:" + strings.Repeat("a", 64): "pinned",
			"ghcr.io/acme/own:1": "local", "nginx:latest": "current", "quay.io/acme/app:1": "unknown"} {
			p.exec(t, "INSERT INTO docker_image_checks (ref, status, checked_at) VALUES (?, ?, ?)", ref, status, stamp(rigStart))
		}
	}
	due := func() map[string]string {
		t.Helper()
		rows, err := p.env.DB.Read().Query("SELECT ref, retry_after FROM docker_image_checks WHERE retry_after <> ''")
		ok(t, err)
		defer func() { _ = rows.Close() }()
		out := map[string]string{}
		for rows.Next() {
			var ref, at string
			ok(t, rows.Scan(&ref, &at))
			out[ref] = at
		}
		ok(t, rows.Err())
		return out
	}
	r.clock.Advance(time.Hour)
	now := stamp(rigStart.Add(time.Hour))
	want := map[string]string{"ghcr.io/acme/app:1": now, "ghcr.io/acme/web:2": now}
	for _, c := range []struct {
		what   string
		change func() error
		want   map[string]string
	}{
		{"a sign-in", func() error { return p.Put(ctx, login("ghcr.io", Accepted)) }, want},
		{"a sign-in to Docker Hub", func() error { return p.Put(ctx, login(Hub, Accepted)) }, map[string]string{"nginx:latest": now}},
		{"a run", func() error { return p.Sync(ctx) }, map[string]string{}},
		{"a sign-out", func() error { return p.Remove(ctx, "ghcr.io") }, want},
		{"a sign-out of what is not there", func() error { return p.Remove(ctx, "ghcr.io") }, map[string]string{}},
		{"the end of Docker", func() error { return p.RemoveAll(ctx) }, map[string]string{"nginx:latest": now}},
	} {
		reset()
		ok(t, c.change())
		if got := due(); !maps.Equal(got, c.want) {
			t.Errorf("after %s these are due: %v, want %v", c.what, got, c.want)
		}
	}
	// The text is one that the check reads as a time.
	if at, err := time.Parse("2006-01-02T15:04:05.000000000Z", now); err != nil || !at.Equal(rigStart.Add(time.Hour)) {
		t.Errorf("%s = %v, %v", now, at, err)
	}
}
