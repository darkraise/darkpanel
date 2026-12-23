// Package check measures targets, a website, a port, a certificate or a machine each, in batches that share the pace
// and the limits of a host. The agent runs it; the controller parses its targets and words its reasons with it.
package check

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/netguard"
)

const (
	maxChecks  = 100 // of a batch
	maxOpen    = 64  // of all batches
	pace       = 100 * time.Millisecond
	batchTime  = 45 * time.Second
	clockSlack = 5 * time.Second
)

// RunInput is one batch.
type RunInput struct {
	Checks []Check   `json:"checks" jsonschema_description:"At most 100."`
	At     time.Time `json:"at" jsonschema_description:"The controller's time, by which certificates are judged."`
	Now    bool      `json:"now,omitempty" jsonschema_description:"A person waits, so the checks start at once and not one each 100 ms."`
}

// Check is one measurement to take. A setting its kind does not use is refused.
type Check struct {
	ID              string `json:"id" jsonschema_description:"Names the check in the answer; each id stands once in a batch."`
	Kind            string `json:"kind" jsonschema_description:"http | tcp | tls | ping."`
	Target          string `json:"target" jsonschema_description:"A URL for http, host:port for tcp and tls, a host for ping."`
	ServerName      string `json:"serverName,omitempty" jsonschema_description:"tls: the name to ask for and to verify, when it is not the target's host."`
	ExpectStatus    string `json:"expectStatus,omitempty" jsonschema_description:"http: the accepted codes and ranges, such as 200-299,401; empty for 200-299."`
	ExpectText      string `json:"expectText,omitempty" jsonschema_description:"http: a text the first 1 MiB of the answer must hold."`
	NoRedirects     bool   `json:"noRedirects,omitempty" jsonschema_description:"http: take a redirect as the answer instead of following it."`
	AcceptUntrusted bool   `json:"acceptUntrusted,omitempty" jsonschema_description:"http and tls: a certificate that is not valid is reported and does not fail the check."`
	TimeoutSeconds  int    `json:"timeoutSeconds" jsonschema_description:"1 to 30."`
}

// RunOutput is what a batch measured.
type RunOutput struct {
	Results []Result `json:"results" jsonschema_description:"One for each check, in order."`
}

// Result is what one check measured.
type Result struct {
	ID          string       `json:"id" jsonschema_description:"The check's."`
	Outcome     string       `json:"outcome" jsonschema:"enum=ok,enum=failed,enum=unmeasured,enum=skipped" jsonschema_description:"failed says something about the target; unmeasured and skipped do not."`
	Reason      string       `json:"reason" jsonschema_description:"Why it did not pass; empty for ok."`
	StartedMs   int          `json:"startedMs" jsonschema_description:"From the start of the batch to that of the check, in milliseconds."`
	Ms          int          `json:"ms" jsonschema_description:"How long the answer took, in milliseconds: to the end of the last headers, of the connection, of the handshake, or the round trip. Without an answer: until the check ended."`
	Status      int          `json:"status" jsonschema_description:"http: the code of the last answer; 0 without one."`
	Address     string       `json:"address" jsonschema_description:"The IP address that answered or was tried; empty without one."`
	Network     string       `json:"network" jsonschema_description:"Of the address: public | nearby (public, but at most two routers away) | tailnet | private | local (the host itself); empty without an address."`
	BothTried   bool         `json:"bothTried" jsonschema_description:"Whether the target has addresses of IPv4 and of IPv6, and no connection to either could be opened."`
	FinalHost   string       `json:"finalHost" jsonschema_description:"http: the host the last redirect led to, when it is not the target's."`
	Faults      []string     `json:"faults" jsonschema_description:"What is wrong with the certificate that ended the check, which can be that of a host a redirect led to."`
	Certificate *Certificate `json:"certificate" jsonschema:"nullable" jsonschema_description:"The one shown for the target's own name; null without one."`
}

func (r *Result) end(reason string) { r.Reason, r.Outcome = reason, Outcome(reason) }

// Valid reports whether r can be the result of a check of kind. The controller believes no other: a host that somebody
// took over can answer anything, and what it says is stored, shown and told to people.
func (r Result) Valid(kind string) bool {
	const longest = int(batchTime / time.Millisecond)
	outcome := Outcome(r.Reason)
	return outcome != "" && outcome == r.Outcome && r.StartedMs >= 0 && r.StartedMs <= longest && r.Ms >= 0 && r.Ms <= longest &&
		r.Status >= 0 && r.Status <= 999 && // a server can answer any three digits
		(r.Address == "" && r.Network == "" || validAddress(r.Address, r.Network)) &&
		(r.FinalHost == "" || len(r.FinalHost) <= maxName && isHost(r.FinalHost) && !strings.ContainsFunc(r.FinalHost, unprintable)) &&
		validFaults(r.Faults) && (r.Certificate == nil || (kind == KindHTTP || kind == KindTLS) && r.Certificate.valid())
}

func (c Certificate) valid() bool {
	a, err := netip.ParseAddr(c.Address)
	return err == nil && validAddress(c.Address, netguard.Network(a)) && c.Issuer == printable(c.Issuer) && validFaults(c.Faults) &&
		Sendable(c.NotBefore).Equal(c.NotBefore) && Sendable(c.NotAfter).Equal(c.NotAfter)
}

// validAddress reports whether address is written as a check writes one and can be in network. Any address can be one of
// the host itself.
func validAddress(address, network string) bool {
	a, err := netip.ParseAddr(address)
	if err != nil || a.Zone() != "" || a.String() != address {
		return false
	}
	actual := netguard.Network(a)
	return network == actual || network == "local" || network == "nearby" && actual == "public"
}

// validFaults reports whether each of the faults is one that judge names, and none stands there twice.
func validFaults(faults []string) bool {
	for i, f := range faults {
		if !slices.Contains(allFaults[:], f) || slices.Contains(faults[:i], f) {
			return false
		}
	}
	return true
}

// Runner runs batches. Those of one host share a Runner, and with it the pace of their starts and the number of open
// checks. It holds next to nothing before its first batch.
type Runner struct {
	open  chan struct{} // one token for each open check
	store trustStore

	mu   sync.Mutex
	next time.Time // the earliest start of the next check that is spaced
	near map[netip.Addr]*proximity

	// What a test replaces.
	lookup   func(ctx context.Context, host string, patience time.Duration) ([]netip.Addr, error)
	dial     func(ctx context.Context, d *net.Dialer, to netip.AddrPort) (net.Conn, error)
	packets  func(ctx context.Context, network string, hops int) (net.PacketConn, error)
	source   func(netip.Addr) (netip.Addr, error)
	networks func() ([]netip.Prefix, error)
	judge    func(shown []*x509.Certificate, name string, roots *x509.CertPool, now time.Time) ([]string, time.Time)
	within   func(ctx context.Context, p *probe) bool // whether the address p reached is at most two routers away
	wall     func() time.Time
}

// NewRunner returns a Runner for this host.
func NewRunner() *Runner {
	return &Runner{open: make(chan struct{}, maxOpen), store: trustStore{file: storeFile}, near: map[netip.Addr]*proximity{},
		lookup: lookupBy((&net.Dialer{}).DialContext), dial: dial, packets: openPackets, source: source, networks: networks,
		judge: judge, within: withinTwoRouters, wall: time.Now}
}

// refusal refuses a batch as a whole. Everything else that is wrong with a check is a result of that check.
func (in RunInput) refusal() error {
	refuse := func(path, message string) error {
		return &errcode.Error{Code: errcode.InvalidInput, Detail: "the batch is invalid",
			Fields: []errcode.FieldError{{Path: path, Message: message}}}
	}
	if len(in.Checks) > maxChecks {
		return refuse("/checks", fmt.Sprintf("at most %d", maxChecks))
	}
	seen := make(map[string]bool, len(in.Checks))
	for i, c := range in.Checks {
		if c.ID == "" || seen[c.ID] {
			return refuse(fmt.Sprintf("/checks/%d/id", i), "each check has an id of its own")
		}
		seen[c.ID] = true
	}
	return nil
}

// Run takes the checks of a batch and returns when the slowest of them ended, after 45 s at the latest. When ctx ends
// before, it answers its error.
func (r *Runner) Run(ctx context.Context, log *slog.Logger, in RunInput) (RunOutput, error) {
	if err := in.refusal(); err != nil {
		return RunOutput{}, err
	}
	// The checks of a minute leave more garbage than the agent holds otherwise, and Go would keep it for later.
	defer debug.FreeOSMemory()
	began, wall := time.Now(), r.wall().Round(0)
	end := began.Add(batchTime)
	batch, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	results := make([]Result, len(in.Checks))
	networks := sync.OnceValues(r.networks)
	var running sync.WaitGroup
	for i, c := range in.Checks {
		res := &results[i]
		*res = Result{ID: c.ID, Faults: []string{}}
		target, statuses, errs := c.parse()
		if errs != nil {
			res.end(NotSupported)
			continue
		}
		timeout := time.Duration(c.TimeoutSeconds) * time.Second
		if !r.admit(batch, end.Add(-timeout), in.Now) {
			res.end(PlaceBusy)
			continue
		}
		p := &probe{r: r, check: c, target: target, statuses: statuses, timeout: timeout, began: time.Now(), log: log, res: res,
			networks: networks, now: func() time.Time { return in.At.Add(time.Since(began)) }}
		res.StartedMs = milliseconds(p.began.Sub(began))
		running.Go(func() {
			defer func() { <-r.open }()
			p.run(batch)
		})
	}
	running.Wait()
	if err := ctx.Err(); err != nil {
		return RunOutput{}, err
	}
	if jump := r.wall().Round(0).Sub(wall) - time.Since(began); jump.Abs() > clockSlack {
		for i := range results { // the machine slept or its clock was set, so no time of this batch means anything
			results[i] = Result{ID: results[i].ID, Faults: []string{}}
			results[i].end(PlaceBusy)
		}
	}
	return RunOutput{Results: results}, nil
}

// admit waits until a check may open: for one of the places among the open ones and, unless the check starts at once,
// for its turn. It reports false when latest passes before that or ctx ends.
func (r *Runner) admit(ctx context.Context, latest time.Time, atOnce bool) bool {
	ctx, cancel := context.WithDeadline(ctx, latest)
	defer cancel()
	if ctx.Err() != nil {
		return false // without a turn, which another batch can use
	}
	select {
	case r.open <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	if atOnce || sleepUntil(ctx, r.turn()) {
		return true
	}
	<-r.open
	return false
}

// turn takes the next start of the pace that all batches share.
func (r *Runner) turn() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	start := time.Now()
	if r.next.After(start) {
		start = r.next
	}
	r.next = start.Add(pace)
	return start
}

// sleepUntil reports whether at came before the end of ctx.
func sleepUntil(ctx context.Context, at time.Time) bool {
	timer := time.NewTimer(time.Until(at))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
	return ctx.Err() == nil
}

// milliseconds rounds up, so that nothing took 0 ms.
func milliseconds(d time.Duration) int { return int((d + time.Millisecond - 1) / time.Millisecond) }

// probe is one check under way. Its steps run on one goroutine.
type probe struct {
	r        *Runner
	check    Check
	target   Target
	statuses Statuses
	timeout  time.Duration
	began    time.Time
	networks func() ([]netip.Prefix, error)
	now      func() time.Time // the controller's
	log      *slog.Logger
	res      *Result

	at netip.AddrPort // where the last connection went
}

// failure ends a check with the reason it holds.
type failure string

func (f failure) Error() string { return string(f) }

// run takes the check and fills its result. A panic, which only an answer nobody thought of can cause, becomes a bad
// answer: it must not end the agent, which every check would then do again.
func (p *probe) run(batch context.Context) {
	err := p.protect("check", func() error {
		ctx, cancel := context.WithTimeout(batch, p.timeout)
		defer cancel()
		err := p.measure(ctx)
		if p.res.Ms == 0 {
			p.answered()
		}
		if p.at.IsValid() {
			// No check goes to an address with a zone, and in a redirect the zone is what the server likes.
			p.at = netip.AddrPortFrom(p.at.Addr().WithZone(""), p.at.Port())
			p.res.Address = p.at.Addr().String()
			p.res.Network = p.network(batch, err == nil)
		}
		return err
	})
	why, _ := errors.AsType[failure](err)
	p.res.end(string(why))
}

// protect answers BadAnswer for a panic of f, which is logged without what the server sent.
func (p *probe) protect(what string, f func() error) error {
	err := lifecycle.Protect(p.log, "monitors", what+" of kind "+p.check.Kind, f)
	if _, known := errors.AsType[failure](err); err != nil && !known {
		return failure(BadAnswer)
	}
	return err
}

// answered notes that the answer is complete now.
func (p *probe) answered() { p.res.Ms = milliseconds(time.Since(p.began)) }

// measure takes the check. Every error it answers but that of a panic is a failure.
func (p *probe) measure(ctx context.Context) error {
	switch p.check.Kind {
	case KindHTTP:
		return p.website(ctx)
	case KindPing:
		return p.ping(ctx)
	}
	if p.check.Kind == KindTLS && !p.canVerify() {
		return failure(NoTrustStore)
	}
	conn, err := p.connect(ctx, p.target.Host, p.target.Port, netip.Addr{})
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if p.check.Kind == KindTCP {
		p.answered()
		return nil
	}
	name := p.target.Host
	if p.check.ServerName != "" {
		name = p.check.ServerName
	}
	_, err = p.secure(ctx, conn, name, true)
	return err
}
