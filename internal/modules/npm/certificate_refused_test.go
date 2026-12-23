package npm

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/npm/fake"
	"github.com/darkraise/darkpanel/internal/modules/npm/npmapi"
)

func TestCertificateRefused(t *testing.T) {
	const refusal = `{"error":{"code":500,"message":"Internal Error"}}`
	for _, tc := range []struct {
		name    string
		setup   func(h *thHost, n nm) nm
		domains []string
		says    string // of a refused order; "" for one that stays in doubt
	}{
		{name: "Let's Encrypt refused", domains: []string{"hs.example.com"}, setup: func(h *thHost, n nm) nm {
			h.npm.Fail(http.MethodPost, "/api/nginx/certificates", fake.Fault{Status: 500, Body: refusal})
			return n
		}, says: "Let's Encrypt did not issue a certificate for hs.example.com; its DNS record must point at this host, and port 80 must be reachable from the internet"},
		{name: "Let's Encrypt refused names that an earlier certificate covers", domains: []string{"hs.example.com", "a.example.com"}, setup: func(h *thHost, n nm) nm {
			h.npm.SeedCertificate(npmapi.Certificate{CreatedOn: thStart.Add(-time.Hour).Format(fake.CreatedOnLayout), Provider: "letsencrypt",
				DomainNames: []string{"a.example.com", "hs.example.com"}})
			h.npm.Fail(http.MethodPost, "/api/nginx/certificates", fake.Fault{Status: 500, Body: refusal})
			return n
		}, says: "Let's Encrypt did not issue a certificate for a.example.com, hs.example.com; their DNS records must point at this host, and port 80 must be reachable from the internet"},
		{name: "the nginx in front gave up with 504", domains: []string{"hs.example.com"}, setup: func(h *thHost, n nm) nm {
			h.npm.Fail(http.MethodPost, "/api/nginx/certificates", fake.Fault{Status: 504, Body: "<html>504 Gateway Time-out</html>"})
			return n
		}},
		{name: "the nginx in front answered 502", domains: []string{"hs.example.com"}, setup: func(h *thHost, n nm) nm {
			h.npm.Fail(http.MethodPost, "/api/nginx/certificates", fake.Fault{Status: 502, Body: refusal})
			return n
		}},
		{name: "a 500 that is not NPM's own", domains: []string{"hs.example.com"}, setup: func(h *thHost, n nm) nm {
			h.npm.Fail(http.MethodPost, "/api/nginx/certificates", fake.Fault{Status: 500, Body: "<html>500</html>"})
			return n
		}},
		{name: "a refusal whose certificate is there", domains: []string{"hs.example.com"}, setup: func(h *thHost, n nm) nm {
			h.npm.SetClock(h.clock.Now)
			return ceReplaceCreate(n, func(ctx context.Context, live npmAPI, b npmapi.CertificateBody) (npmapi.Certificate, error) {
				if _, err := live.CreateCertificate(ctx, b); err != nil {
					return npmapi.Certificate{}, err
				}
				return npmapi.Certificate{}, &npmapi.APIError{Status: 500, Code: 500}
			})
		}},
		{name: "no answer", domains: []string{"hs.example.com"}, setup: func(_ *thHost, n nm) nm {
			return ceReplaceCreate(n, func(context.Context, npmAPI, npmapi.CertificateBody) (npmapi.Certificate, error) {
				return npmapi.Certificate{}, errors.New("npm: connection reset by peer")
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newTHHost(t)
			h.deployed()
			reg, err := core.NewRegistry(module{n: tc.setup(h, h.nm())})
			if err != nil {
				t.Fatal(err)
			}
			eng, err := lifecycle.New(lifecycle.Config{Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(),
				Journal: &coretest.MemJournal{}, Redact: schema.Redact, Base: h.env("")})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(eng.Close)
			pv, err := eng.Plan(ctx, thPrincipal, core.ActionRef{Name: "npm.certificate.request", Version: 1}, puJSON(t, CertificateInput{Domains: tc.domains}), core.PlanOptions{})
			if err != nil {
				t.Fatal(err)
			}
			v, err := eng.Apply(ctx, thPrincipal, pv.PlanID, core.ApplyOptions{})
			for deadline := time.Now().Add(10 * time.Second); err == nil && v.State == core.StateApplying; v, err = eng.Change(ctx, v.ID) {
				if time.Now().After(deadline) {
					t.Fatal("the request goes on")
				}
				time.Sleep(2 * time.Millisecond)
			}
			if err != nil {
				t.Fatal(err)
			}
			effects, err := eng.Effects(ctx, v.ID)
			if err != nil || len(effects) != 1 {
				t.Fatalf("effects %+v, %v; want one", effects, err)
			}
			var locks int
			if err := h.db.Read().QueryRow("SELECT count(*) FROM core_locks").Scan(&locks); err != nil {
				t.Fatal(err)
			}
			if tc.says != "" {
				if v.State != core.StateFailed || v.Error == nil || v.Error.Code != string(errcode.NPMCertificateFailed) || v.Error.Message != tc.says {
					t.Errorf("the change is %s with %+v, want it failed with %s: %s", v.State, v.Error, errcode.NPMCertificateFailed, tc.says)
				}
				if effects[0].State != core.EffectSkipped || locks != 0 {
					t.Errorf("effect %s and %d locks, want nothing in doubt", effects[0].State, locks)
				}
				return
			}
			if v.State != core.StateNeedsRepair || effects[0].State == core.EffectSkipped || locks == 0 {
				t.Errorf("the change is %s, its effect %s, %d locks held; want it in doubt", v.State, effects[0].State, locks)
			}
			if v.Error != nil && strings.Contains(v.Error.Code, "certificate_failed") {
				t.Errorf("error %+v, though nobody knows", v.Error)
			}
		})
	}
}
