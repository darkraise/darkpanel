package rules

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
)

// sent are the answers of one check of a host as they come from its agent,
// null for a read that failed.
type sent struct {
	Facts, Exposure, Updates, AutoUpdates, Reboot, Fail2ban json.RawMessage
}

func answered[T any](raw json.RawMessage) Read[T] {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return Read[T]{Err: formless(nil)}
	}
	return Answer[T](raw, nil)
}

// FuzzJudge judges whatever an agent may send, twice, the second time beside
// what the first left.
func FuzzJudge(f *testing.F) {
	seed := func(h *fixture) {
		f.Add([]byte(encode(f, sent{Facts: encode(f, h.Facts), Exposure: encode(f, h.Exposure.Answer), Updates: encode(f, h.Updates.Answer),
			AutoUpdates: encode(f, h.AutoUpdates.Answer), Reboot: encode(f, h.Reboot.Answer), Fail2ban: encode(f, h.Fail2ban.Answer)})))
	}
	for _, c := range slices.Concat(allCases...) {
		h := healthy(f)
		if c.change != nil {
			c.change(h)
		}
		seed(h)
	}
	for _, name := range []string{"n", "a'b\nc\u202e", "-x"} {
		h := healthy(f)
		everythingWrong(h)
		renamed(h, name)
		seed(h)
	}
	now := time.Date(2026, 12, 22, 13, 22, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, data []byte) {
		var in sent
		if json.Unmarshal(data, &in) != nil {
			t.Skip()
		}
		read, err := DecodeFacts(in.Facts)
		if err != nil {
			t.Skip()
		}
		a := Answers{Facts: read, Exposure: answered[firewall.ExposureView](in.Exposure), Updates: answered[Updates](in.Updates), AutoUpdates: answered[AutoUpdates](in.AutoUpdates),
			Reboot: answered[Reboot](in.Reboot), Fail2ban: answered[Fail2ban](in.Fail2ban)}
		Clean(&a)
		first := Judge(a, Rows{}, now.Add(-30*day), now)
		sound(t, first)
		rows := Rows{Updates: first.Updates, UpdatesAt: now}
		for _, o := range first.Outcomes {
			for _, g := range o.Findings[:min(len(o.Findings), report.MaxFindings)] {
				rows.Findings = append(rows.Findings, Known{Check: o.ID, Object: g.Object, Severity: g.Severity, Value: g.Data.Value, FirstSeen: now})
			}
		}
		again := Judge(a, rows, now.Add(-30*day), now.Add(day))
		sound(t, again)
		for _, o := range again.Outcomes {
			for _, object := range o.Unconfirmed {
				if slices.ContainsFunc(o.Findings, func(g Finding) bool { return g.Object == object }) {
					t.Errorf("%s: %q is found and not confirmed", o.ID, object)
				}
			}
		}
	})
}
