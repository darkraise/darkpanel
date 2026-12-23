package check

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// starts notes when each check opened its connection.
type starts struct {
	mu     sync.Mutex
	at     map[string]time.Time
	order  []string
	open   int
	most   int
	silent bool // a connection takes until its check is over
}

func (s *starts) runner() *Runner {
	r := NewRunner()
	s.at = map[string]time.Time{}
	r.lookup = func(_ context.Context, host string, _ time.Duration) ([]netip.Addr, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.at[host] = time.Now()
		s.order = append(s.order, host)
		return []netip.Addr{netip.MustParseAddr(inside1)}, nil
	}
	r.dial = func(ctx context.Context, _ *net.Dialer, _ netip.AddrPort) (net.Conn, error) {
		s.mu.Lock()
		s.open++
		s.most = max(s.most, s.open)
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.open--
		}()
		if s.silent {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		here, there := net.Pipe()
		_ = there.Close()
		return here, nil
	}
	return r
}

// batch is n checks of ports whose hosts are called name-0, name-1 and so on.
func batch(name string, n, seconds int) []Check {
	out := make([]Check, n)
	for i := range out {
		host := fmt.Sprintf("%s-%d", name, i)
		out[i] = Check{ID: host, Kind: KindTCP, Target: host + ":80", TimeoutSeconds: seconds}
	}
	return out
}

func mustRun(t *testing.T, r *Runner, in RunInput) []Result {
	t.Helper()
	out, err := r.Run(t.Context(), slog.New(slog.DiscardHandler), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != len(in.Checks) {
		t.Fatalf("%d results for %d checks", len(out.Results), len(in.Checks))
	}
	for i, res := range out.Results {
		if res.ID != in.Checks[i].ID || !res.Valid(in.Checks[i].Kind) {
			t.Fatalf("result %d is %+v, want a valid one of %s", i, res, in.Checks[i].ID)
		}
	}
	return out.Results
}

func outcomes(results []Result) map[string]int {
	out := map[string]int{}
	for _, r := range results {
		out[r.Outcome]++
	}
	return out
}

func TestBatchLimits(t *testing.T) {
	t.Run("pace", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := &starts{}
			r := s.runner()
			began := time.Now()
			var both sync.WaitGroup
			var results [2][]Result
			for i, name := range []string{"a", "b"} {
				both.Go(func() { results[i] = mustRun(t, r, RunInput{Checks: batch(name, 40, 10)}) })
			}
			both.Wait()
			for i, name := range []string{"a", "b"} {
				own := slices.DeleteFunc(slices.Clone(s.order), func(h string) bool { return !strings.HasPrefix(h, name) })
				for n, res := range results[i] {
					if want := fmt.Sprintf("%s-%d", name, n); own[n] != want {
						t.Fatalf("batch %s: check %d started as number %d", name, n, slices.Index(own, want))
					}
					if res.Outcome != OK || int64(res.StartedMs) != s.at[res.ID].Sub(began).Milliseconds() {
						t.Errorf("%s: %+v, want it to have started after %v", res.ID, res, s.at[res.ID].Sub(began))
					}
				}
			}
			for n := 1; n < len(s.order); n++ {
				if gap := s.at[s.order[n]].Sub(s.at[s.order[n-1]]); gap < 100*time.Millisecond {
					t.Fatalf("%s started %v after %s", s.order[n], gap, s.order[n-1])
				}
				if n > 1 && s.order[n][0] == s.order[n-1][0] && n < 79 {
					t.Fatalf("batch %c had two turns in a row, at %d", s.order[n][0], n)
				}
			}
			if took := time.Since(began); took != 7900*time.Millisecond {
				t.Errorf("80 checks took %v, want 7.9 s", took)
			}
		})
	})
	t.Run("at once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := &starts{}
			r := s.runner()
			began := time.Now()
			if got := outcomes(mustRun(t, r, RunInput{Checks: batch("a", 100, 10), Now: true})); got[OK] != 100 || time.Since(began) != 0 {
				t.Errorf("a batch somebody waits for: %v after %v", got, time.Since(began))
			}
		})
	})
	t.Run("slots", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := &starts{silent: true}
			r := s.runner()
			began := time.Now()
			var both sync.WaitGroup
			for i, now := range []bool{false, true} {
				both.Go(func() {
					got := outcomes(mustRun(t, r, RunInput{Checks: batch(fmt.Sprint(i), 100, 10), Now: now}))
					if got[Failed] != 100 {
						t.Errorf("silent targets: %v, want all to fail", got)
					}
				})
			}
			both.Wait()
			if s.most != 64 || s.open != 0 {
				t.Errorf("%d checks were open at once, want 64", s.most)
			}
			if took := time.Since(began); took > 45*time.Second {
				t.Errorf("the batches took %v", took)
			}
			if len(r.open) != 0 {
				t.Errorf("%d places are still taken", len(r.open))
			}
		})
	})
	t.Run("time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := &starts{silent: true}
			r := s.runner()
			began := time.Now()
			// 64 of them hold their places until 30 s after the start and later. Of the others only those can begin
			// then that end within the 45 s.
			checks := slices.Concat(batch("slow", 70, 30), batch("late", 1, 16), batch("just", 1, 14), batch("fast", 20, 1))
			results := mustRun(t, r, RunInput{Checks: checks})
			for i, res := range results {
				want := Timeout
				if i >= 64 && i <= 70 {
					want = PlaceBusy
				}
				if res.Reason != want || res.Outcome != Outcome(want) {
					t.Errorf("%s: %s %s, want %s", res.ID, res.Outcome, res.Reason, want)
				}
				if want == PlaceBusy && !s.at[res.ID].IsZero() {
					t.Errorf("%s was skipped but looked up", res.ID)
				}
			}
			if took := time.Since(began); took > 45*time.Second {
				t.Errorf("the batch took %v, want at most 45 s", took)
			}
			// The checks that were skipped took no turns of the pace.
			if wait := r.next.Sub(s.at["fast-19"]); wait != 100*time.Millisecond {
				t.Errorf("the next check can start %v after the last one", wait)
			}
		})
	})
	t.Run("turns", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := &starts{}
			r := s.runner()
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()
			_, _ = r.Run(ctx, slog.New(slog.DiscardHandler), RunInput{Checks: batch("gone", 100, 10)})
			if len(r.open) != 0 {
				t.Errorf("a batch that was given up still holds %d places", len(r.open))
			}
			began := time.Now()
			_ = mustRun(t, r, RunInput{Checks: batch("a", 1, 10)})
			if wait := s.at["a-0"].Sub(began); wait > 150*time.Millisecond {
				t.Errorf("a batch that was given up holds back the next one by %v", wait)
			}
		})
	})
	t.Run("clock", func(t *testing.T) {
		for _, jump := range []time.Duration{time.Hour, -time.Hour, 6 * time.Second, 4 * time.Second, 0} {
			synctest.Test(t, func(t *testing.T) {
				s := &starts{silent: true}
				r := s.runner()
				began := time.Now()
				r.wall = func() time.Time {
					if time.Since(began) > time.Second {
						return time.Now().Add(jump)
					}
					return time.Now()
				}
				in := RunInput{Checks: append(batch("a", 2, 2), Check{ID: "odd", Kind: "dns"})}
				want := Result{Outcome: Skipped, Reason: PlaceBusy, Faults: []string{}}
				for _, res := range mustRun(t, r, in) {
					want.ID = res.ID
					if skipped := fmt.Sprint(res) == fmt.Sprint(want); skipped != (jump.Abs() > 5*time.Second) {
						t.Errorf("a clock that jumps by %v: %+v", jump, res)
					}
				}
			})
		}
	})
	t.Run("refusals", func(t *testing.T) {
		r := (&starts{}).runner()
		refused := func(what string, checks []Check, path string) {
			t.Helper()
			_, err := r.Run(t.Context(), slog.New(slog.DiscardHandler), RunInput{Checks: checks, Now: true})
			var e *errcode.Error
			if !errors.As(err, &e) || e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != path {
				t.Errorf("%s: %v, want %s at %s", what, err, errcode.InvalidInput, path)
			}
		}
		refused("101 checks", batch("a", 101, 10), "/checks")
		twice := batch("a", 3, 10)
		twice[2].ID = twice[0].ID
		refused("an id that stands twice", twice, "/checks/2/id")
		nameless := batch("a", 3, 10)
		nameless[1].ID = ""
		refused("no id", nameless, "/checks/1/id")
		if got := mustRun(t, r, RunInput{Checks: batch("a", 100, 10), Now: true}); outcomes(got)[OK] != 100 {
			t.Errorf("100 checks: %v", outcomes(got))
		}
		if got := mustRun(t, r, RunInput{}); len(got) != 0 {
			t.Errorf("an empty batch: %v", got)
		}
	})
	t.Run("not supported", func(t *testing.T) {
		r := (&starts{}).runner()
		checks := batch("a", 4, 10)
		checks[1].Kind = "dns"
		checks[2].Target = "169.254.169.254:80"
		results := mustRun(t, r, RunInput{Checks: checks, Now: true})
		for i, want := range []string{"", NotSupported, NotSupported, ""} {
			if results[i].Reason != want || results[i].Outcome != Outcome(want) {
				t.Errorf("check %d: %+v, want %q", i, results[i], want)
			}
		}
	})
	t.Run("reader gone", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := &starts{silent: true}
			r := s.runner()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			began := time.Now()
			_, err := r.Run(ctx, slog.New(slog.DiscardHandler), RunInput{Checks: batch("a", 100, 10)})
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != 3*time.Second {
				t.Errorf("the batch ended with %v after %v, want it to end with its reader", err, time.Since(began))
			}
			if len(r.open) != 0 || s.open != 0 {
				t.Errorf("%d places are taken and %d connections open", len(r.open), s.open)
			}
		})
	})
}

// TestResultShape shows what a reader of the answer sees: no list is null, and only the certificate can be missing.
func TestResultShape(t *testing.T) {
	r := (&starts{}).runner()
	out := mustRun(t, r, RunInput{Checks: []Check{{ID: "x", Kind: "dns"}}, Now: true})
	got, err := json.Marshal(out[0])
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"x","outcome":"unmeasured","reason":"not_supported","startedMs":0,"ms":0,"status":0,"address":"","network":"","bothTried":false,"finalHost":"","faults":[],"certificate":null}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if empty, err := json.Marshal(RunOutput{Results: mustRun(t, r, RunInput{})}); err != nil || string(empty) != `{"results":[]}` {
		t.Errorf("an empty batch reads as %s, %v", empty, err)
	}
}
