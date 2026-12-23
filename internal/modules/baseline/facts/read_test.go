package facts

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// testEnv is the environment of a read; its runner knows no program.
func testEnv(t *testing.T) core.Env {
	t.Helper()
	return core.Env{Log: slog.New(slog.DiscardHandler), Clock: coretest.NewFakeClock(testDay), Exec: programs{}}
}

var testDay = time.Date(2026, 12, 22, 4, 12, 0, 0, time.UTC)

// parts is a reader whose parts are all whole and empty, but for those of
// some.
func parts(some map[string]partFunc) *reader {
	r := &reader{turn: make(chan struct{}, 1), stuck: map[string]bool{}, parts: map[string]partFunc{}}
	for _, name := range Parts() {
		r.parts[name] = func(context.Context, core.Env, Input) (reading, error) { return reading{set: func(*Facts) {}}, nil }
	}
	r.parts[PartOS] = func(context.Context, core.Env, Input) (reading, error) {
		return reading{set: func(f *Facts) { f.OS = &OS{ID: "debian"} }}, nil
	}
	for name, read := range some {
		r.parts[name] = read
	}
	return r
}

func gap(f Facts, part string) (Gap, bool) {
	i := slices.IndexFunc(f.Failed, func(g Gap) bool { return g.Part == part })
	if i < 0 {
		return Gap{}, false
	}
	return f.Failed[i], true
}

// A part that fails, panics or is read in part only is named with its reason
// and leaves the others as they are.
func TestAFailedPartIsNamed(t *testing.T) {
	r := parts(map[string]partFunc{
		PartSudo: func(context.Context, core.Env, Input) (reading, error) {
			return reading{}, errors.New("platform: open /etc/sudoers:\n permission denied")
		},
		PartApt: func(context.Context, core.Env, Input) (reading, error) {
			return reading{set: func(f *Facts) { f.Apt = &Apt{Unsigned: []string{"/etc/apt/sources.list"}, Settings: []string{}} },
				missed: []string{"files below /srv (nfs4)", "apt-config"}}, nil
		},
		PartListeners: func(context.Context, core.Env, Input) (reading, error) {
			return reading{}, errors.New("netstat: read /proc/net/tcp: no such file")
		},
		PartDocker: func(context.Context, core.Env, Input) (reading, error) { panic("a secret") },
		PartAccounts: func(context.Context, core.Env, Input) (reading, error) {
			return reading{set: func(f *Facts) { f.Accounts = []Account{{Name: "root"}} }, cut: true}, nil
		},
		PartKernel: func(context.Context, core.Env, Input) (reading, error) {
			return reading{}, errcode.New(errcode.ModuleUnavailable, "no kernel here")
		},
	})
	f, err := r.Read(context.Background(), testEnv(t), Input{})
	if err != nil {
		t.Fatal(err)
	}
	want := []Gap{
		{Part: PartSudo, Reason: "open /etc/sudoers: permission denied"},
		{Part: PartApt, Reason: "files below /srv (nfs4); apt-config", Partly: true},
		{Part: PartListeners, Reason: "read /proc/net/tcp: no such file"},
		{Part: PartDocker, Reason: "Reading docker of baseline.host.facts panicked"},
		{Part: PartKernel, Reason: "no kernel here"},
	}
	if !slices.Equal(f.Failed, want) {
		t.Errorf("failed:\n%+v\nwant\n%+v", f.Failed, want)
	}
	if f.OS == nil || f.Apt == nil || len(f.Accounts) != 1 || f.Docker != nil {
		t.Errorf("facts %+v, want the parts that could be read and no other", f)
	}
	if !slices.Equal(f.Cut, []string{PartAccounts}) {
		t.Errorf("cut %q, want the accounts", f.Cut)
	}
}

// A part that never returns costs its own time only, also at the next read,
// and works again once the stuck reading has ended.
func TestAStuckPartHoldsNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		stuck := func(context.Context, core.Env, Input) (reading, error) {
			<-release
			return reading{set: func(*Facts) { t.Error("a reading that ended too late was used") }}, nil
		}
		r := parts(map[string]partFunc{PartSudo: stuck, PartDocker: stuck})
		env := testEnv(t)
		read := func() (Facts, time.Duration) {
			start := time.Now()
			f, err := r.Read(t.Context(), env, Input{})
			if err != nil {
				t.Fatal(err)
			}
			return f, time.Since(start)
		}
		check := func(f Facts, reason string) {
			t.Helper()
			want := []Gap{{Part: PartSudo, Reason: reason}, {Part: PartDocker, Reason: reason}}
			if !slices.Equal(f.Failed, want) || f.OS == nil {
				t.Errorf("failed %+v, want %+v and every other part", f.Failed, want)
			}
		}
		f, took := read()
		check(f, ReasonLate)
		if took != 30*time.Second {
			t.Errorf("the read took %v, want 10 s for sudo and 20 s for docker", took)
		}
		f, took = read()
		check(f, "An earlier reading has not ended")
		if took != 0 {
			t.Errorf("the second read took %v, want no time", took)
		}
		close(release)
		synctest.Wait()
		r.parts[PartSudo], r.parts[PartDocker] = r.parts[PartFiles], r.parts[PartFiles]
		if f, _ = read(); len(f.Failed) != 0 {
			t.Errorf("failed %+v once the stuck readings had ended, want none", f.Failed)
		}
	})
}

func TestPartTime(t *testing.T) {
	longer := map[string]time.Duration{PartExposure: 20 * time.Second, PartDocker: 20 * time.Second, PartSetuid: 35 * time.Second}
	for _, part := range Parts() {
		if want := cmp.Or(longer[part], 10*time.Second); partTime(part) != want {
			t.Errorf("%s has %v, want %v", part, partTime(part), want)
		}
	}
}

// The read answers after 75 seconds with what it has, however many parts do
// not end. Another one waits for its turn, and fails as a whole when that
// does not come.
func TestTheReadEndsInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slow := func(ctx context.Context, _ core.Env, _ Input) (reading, error) {
			<-ctx.Done()
			return reading{}, ctx.Err()
		}
		some := map[string]partFunc{}
		for _, name := range Parts()[1:] {
			some[name] = slow
		}
		r := parts(some)
		env := testEnv(t)
		start := time.Now()
		second := make(chan error, 1)
		go func() {
			time.Sleep(time.Second)
			_, err := r.Read(t.Context(), env, Input{})
			second <- err
		}()
		f, err := r.Read(t.Context(), env, Input{})
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 75*time.Second {
			t.Errorf("the read took %v, want 75 s", took)
		}
		if f.OS == nil || len(f.Failed) != len(Parts())-2 {
			t.Errorf("failed %+v, want every part but the first, and not the exposure that nobody asked for", f.Failed)
		}
		for _, g := range f.Failed {
			if g.Reason != ReasonLate {
				t.Errorf("%s failed with %q, want %q", g.Part, g.Reason, ReasonLate)
			}
		}
		if err := <-second; err != nil && errcode.From(err).Code != errcode.DeadlineExceeded {
			t.Errorf("the second read: %v", err)
		}
	})
}

func TestOneReadAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		running, most := 0, 0
		r := parts(map[string]partFunc{PartSudo: func(context.Context, core.Env, Input) (reading, error) {
			running++
			most = max(most, running)
			time.Sleep(5 * time.Second)
			running--
			return reading{set: func(*Facts) {}}, nil
		}})
		env := testEnv(t)
		start := time.Now()
		ends := make(chan time.Duration, 3)
		for range 3 {
			go func() {
				if _, err := r.Read(t.Context(), env, Input{}); err != nil {
					t.Error(err)
				}
				ends <- time.Since(start)
			}()
		}
		for i := range 3 {
			if end := <-ends; end != time.Duration(i+1)*5*time.Second {
				t.Errorf("read %d ended after %v", i+1, end)
			}
		}
		if most != 1 {
			t.Errorf("%d reads ran at the same time", most)
		}
		hold := make(chan struct{}, 1)
		hold <- struct{}{}
		r.turn = hold
		start = time.Now()
		_, err := r.Read(t.Context(), env, Input{})
		if errcode.From(err).Code != errcode.DeadlineExceeded || time.Since(start) != 75*time.Second {
			t.Errorf("a read that never got its turn: %v after %v, want a code after 75 s", err, time.Since(start))
		}
	})
}

// An answer above 1 MiB drops its largest part and names it.
func TestALargeAnswerDropsItsLargestPart(t *testing.T) {
	long := strings.Repeat("x", 1000)
	many := func(n int) []File { return slices.Repeat([]File{{Path: long, Members: []string{}}}, n) }
	r := parts(map[string]partFunc{
		PartFiles: func(context.Context, core.Env, Input) (reading, error) {
			return reading{set: func(f *Facts) { f.Files = many(800) }, cut: true, missed: []string{"some"}}, nil
		},
		PartSecrets: func(context.Context, core.Env, Input) (reading, error) {
			return reading{set: func(f *Facts) { f.Secrets = many(700) }}, nil
		},
	})
	f, err := r.Read(context.Background(), testEnv(t), Input{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > MaxBytes {
		t.Errorf("the answer has %d bytes", len(raw))
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	if string(keys[PartFiles]) != "[]" || len(f.Secrets) != 700 || f.OS == nil {
		t.Errorf("files %d, secrets %d, os %v: want the files alone to go", len(f.Files), len(f.Secrets), f.OS)
	}
	if want := []Gap{{Part: PartFiles, Reason: "it takes more than an answer may hold"}}; !slices.Equal(f.Failed, want) || len(f.Cut) != 0 {
		t.Errorf("failed %+v, cut %q, want %+v", f.Failed, f.Cut, want)
	}
}
