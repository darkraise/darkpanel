package controller

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

const (
	maxNow  = 50 // monitors of one "Check now"
	nowTime = 45 * time.Second
	fresh   = 5 // seconds for which a check answers another "Check now" as well

	notEnded = "not_ended" // beside the reasons of package check
)

func errNotRunning() error {
	return errcode.New(errcode.MonitorsNotRunning,
		"the controller runs no checks now, for instance while a restored backup waits for its release")
}

// want is a person who waits for a check of monitor n. The reply is "" once it was checked, else the reason why it was
// not.
type want struct {
	n     int64
	reply chan string // with room for it, since the person may have left
}

// tell answers whoever waits for monitor n.
func (s *service) tell(n int64, reason string) {
	for _, reply := range s.waiting[n] {
		reply <- reason
	}
	delete(s.waiting, n)
}

// dismiss answers everybody.
func (s *service) dismiss(reason string) {
	for n := range s.waiting {
		s.tell(n, reason)
	}
}

// hurry sends the checks that people wait for. One that is on its way anyway or has just ended does for them too. A host
// has one such batch at a time, beside those of the schedule, and what is asked for meanwhile goes into the next.
func (s *service) hurry(ctx context.Context, list []known, hosts map[string]place, now int64) {
	wanted := map[string][]*known{} // by place
	left := map[int64]bool{}
	for i := range list {
		k := &list[i]
		if s.waiting[k.n] == nil {
			continue
		}
		left[k.n] = true
		switch {
		case k.pausedAt != 0:
			s.tell(k.n, statePaused)
		case k.PlaceID == "":
			s.tell(k.n, check.PlaceGone)
		case s.isFlying(k):
		case k.checkedAt <= now && now-k.checkedAt < fresh:
			s.tell(k.n, "")
		case s.isHeld(k, hosts[k.PlaceID], now):
			s.tell(k.n, k.problem)
		default:
			wanted[k.PlaceID] = append(wanted[k.PlaceID], k)
		}
	}
	for n := range s.waiting {
		if !left[n] { // it was deleted
			s.tell(n, "")
		}
	}
	for place, list := range wanted {
		if here, _ := s.flying(place, true); here == 0 {
			s.post(ctx, place, list[:min(len(list), maxBatch)], true, now)
		}
	}
}

type monitorCheck struct{}

func (monitorCheck) Read(ctx context.Context, env core.Env, in CheckInput) (CheckOutput, error) {
	q, r := env.DB.Read(), readerOf(env)
	refuse := func(message string) (CheckOutput, error) {
		return CheckOutput{}, refusal([]errcode.FieldError{{Path: "/ids", Message: message}})
	}
	if len(in.IDs) == 0 || len(in.IDs) > maxNow {
		return refuse(fmt.Sprintf("1 to %d monitors", maxNow))
	}
	wants := map[string]want{} // by id
	var asked []want
	var paused []string
	for _, id := range in.IDs {
		if wants[id].reply != nil {
			continue
		}
		k, err := r.find(ctx, q, id)
		if err != nil {
			return CheckOutput{}, err
		}
		if !r.On(k.HostID).Allows(core.ScopeOperate) {
			return CheckOutput{}, errcode.New(errcode.Forbidden, "checking "+k.Name+" needs the operate scope on "+cmp.Or(k.host, "every host"))
		}
		if k.pausedAt != 0 && (k.pausedUntil == 0 || k.pausedUntil > r.now) {
			paused = append(paused, k.Name)
		}
		wants[id] = want{n: k.n, reply: make(chan string, 1)}
		asked = append(asked, wants[id])
	}
	switch {
	case len(paused) == 1:
		return refuse(paused[0] + " is paused; resume it first")
	case len(paused) > 1:
		return refuse(enumerate(paused, maxNamed) + " are paused; resume them first")
	}
	s := current.Load()
	if s == nil || !running.Load() {
		return CheckOutput{}, errNotRunning()
	}
	expired := make(chan struct{})
	timer := env.Clock.AfterFunc(nowTime, func() { close(expired) })
	defer timer.Stop()
	select {
	case s.wants <- asked:
	case <-expired: // the service has not come to it
	case <-s.gone:
		return CheckOutput{}, errNotRunning()
	case <-ctx.Done():
		return CheckOutput{}, ctx.Err()
	}
	reasons := map[string]string{} // by id
	for id, w := range wants {
		select {
		case reasons[id] = <-w.reply:
		case <-expired:
			select {
			case reasons[id] = <-w.reply:
			default:
				reasons[id] = notEnded
			}
		case <-s.gone:
			return CheckOutput{}, errNotRunning()
		case <-ctx.Done():
			return CheckOutput{}, ctx.Err()
		}
	}
	r = readerOf(env)
	var list []known
	var gone error
	for _, id := range in.IDs {
		k, err := r.find(ctx, q, id)
		switch {
		case errcode.From(err).Code == errcode.NotFound: // it was deleted meanwhile
			gone = err
			continue
		case err != nil:
			return CheckOutput{}, err
		}
		list = append(list, k)
	}
	if len(list) == 0 {
		return CheckOutput{}, gone
	}
	views, err := r.views(ctx, q, list)
	if err != nil {
		return CheckOutput{}, err
	}
	out := CheckOutput{Results: make([]Checked, len(list))}
	for i, k := range list {
		out.Results[i] = Checked{ID: k.id, Problem: whyNot(reasons[k.id], r.placeName(k)), Monitor: views[i]}
	}
	return out, nil
}

// whyNot says in words why a monitor was not checked, "" when it was.
func whyNot(reason, place string) string {
	switch reason {
	case notEnded:
		return "the check has not ended yet"
	case statePaused:
		return "it was paused meanwhile"
	}
	return check.Sentence(reason, check.Words{Place: place})
}

type monitorTest struct{}

func (monitorTest) Read(ctx context.Context, env core.Env, in TestInput) (TestOutput, error) {
	if len(in.Checks) == 0 || len(in.Checks) > maxBatch {
		return TestOutput{}, refusal([]errcode.FieldError{{Path: "/checks", Message: fmt.Sprintf("1 to %d checks", maxBatch)}})
	}
	var errs []errcode.FieldError
	kinds := map[string]string{} // by the id of the check
	for i, c := range in.Checks {
		path := fmt.Sprintf("/checks/%d", i)
		if _, twice := kinds[c.ID]; twice || c.ID == "" {
			errs = append(errs, errcode.FieldError{Path: path + "/id", Message: "each check has an id of its own"})
		}
		kinds[c.ID] = c.Kind
		for _, e := range c.Errors() {
			errs = append(errs, errcode.FieldError{Path: path + e.Path, Message: e.Message})
		}
	}
	p, err := findPlace(ctx, env.DB.Read(), in.PlaceID)
	if err != nil {
		return TestOutput{}, err
	}
	if why := p.refusal(); why != "" {
		errs = append(errs, errcode.FieldError{Path: "/placeId", Message: why})
	}
	if len(errs) > 0 {
		return TestOutput{}, refusal(errs)
	}
	raw, _ := json.Marshal(check.RunInput{Checks: in.Checks, At: env.Clock.Now(), Now: true}) // checks always marshal
	run, cancel := context.WithTimeout(ctx, batchTime)
	defer cancel()
	var results map[string]check.Result
	answer, err := (*dispatcher.Load()).ReadInternal(run, env.Principal, p.id, refTry, raw)
	if err == nil {
		results, err = accepted(answer, kinds)
	}
	switch {
	case ctx.Err() != nil:
		return TestOutput{}, ctx.Err()
	case err != nil:
		problem := p.problem(err)
		if problem == check.PlaceFailed {
			env.Log.Warn("monitors: a test got no answer", "host", p.id, "error", err)
		}
		return TestOutput{Problem: check.Sentence(problem, check.Words{Place: p.name}), Results: []Tested{}}, nil
	}
	out := TestOutput{Results: make([]Tested, len(in.Checks))}
	for i, c := range in.Checks {
		r, ok := results[c.ID]
		if !ok {
			r.Reason = check.PlaceFailed
		}
		words := check.Words{Place: p.name, TimeoutSeconds: c.TimeoutSeconds, Status: r.Status}
		if len(r.Faults) > 0 {
			words.Fault = r.Faults[0]
		}
		t := Tested{ID: c.ID, Passed: r.Outcome == check.OK, Detail: check.Sentence(r.Reason, words), Ms: r.Ms, Status: r.Status}
		if r.Certificate != nil {
			t.CertificateEnds = &r.Certificate.NotAfter
		}
		out.Results[i] = t
	}
	return out, nil
}
