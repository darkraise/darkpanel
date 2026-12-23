package check

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/darkraise/darkpanel/internal/netguard"
)

const (
	otherFamily = 300 * time.Millisecond // when the other address family joins, as in net.Dialer
	minShare    = 2 * time.Second        // of the time that is left, for each address of a name, as in net.Dialer
)

// reasonOf names what err means for the target; other is the reason of an error that no rule names.
func reasonOf(err error, other string) string {
	var f failure
	var op *net.OpError
	if errors.As(err, &f) {
		return string(f)
	}
	if errors.As(err, &op) && (op.Op == "remote error" || op.Op == "local error") { // an alert of crypto/tls
		return TLSFailed
	}
	if named := netguard.Failure(err); named != "" {
		return named
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return ConnectionClosed
	}
	return other
}

// allowed returns those of addrs a check may go to, in their order, and the rule for them. from is the public address
// whose redirect led there, if one did. It can be a stranger's, and the redirect must not open to a stranger what only
// this host reaches: private addresses, this host itself over a public one, and the public addresses of the machines
// around it, such as those of a LAN with IPv6.
func (p *probe) allowed(from netip.Addr, addrs []netip.Addr) ([]netip.Addr, netguard.Policy, error) {
	policy := netguard.Named
	var own []netip.Prefix
	if from.IsValid() {
		var err error
		if own, err = p.networks(); err != nil {
			return nil, policy, failure(PlaceRefused)
		}
		policy = netguard.NamedPublic
	}
	last := netguard.Carried(from)
	out := slices.DeleteFunc(slices.Clone(addrs), func(a netip.Addr) bool {
		next := netguard.Carried(a)
		return !policy.Allows(a) || next != last && slices.ContainsFunc(own, func(n netip.Prefix) bool {
			return n.Addr() == next || n.Contains(next) && !n.Contains(last)
		})
	})
	switch {
	case len(out) > 0:
		return out, policy, nil
	case from.IsValid() && slices.ContainsFunc(addrs, netguard.Named.Allows):
		return nil, policy, failure(RedirectRefused)
	}
	return nil, policy, failure(AddressRefused)
}

// connect looks host up and opens a connection to one of its addresses; from is the public address whose redirect led
// there, if one did.
func (p *probe) connect(ctx context.Context, host string, port uint16, from netip.Addr) (net.Conn, error) {
	p.at = netip.AddrPort{}
	addrs, err := p.addresses(ctx, host)
	if err != nil {
		return nil, err
	}
	p.at = netip.AddrPortFrom(addrs[0], port)
	addrs, policy, err := p.allowed(from, addrs)
	if err != nil {
		return nil, err
	}
	d := p.race(ctx, policy, addrs, port)
	p.at = netip.AddrPortFrom(d.addr, port)
	if d.err == nil {
		return d.conn, nil
	}
	p.res.BothTried = slices.ContainsFunc(addrs, func(a netip.Addr) bool { return a.Is4() != addrs[0].Is4() })
	reason := reasonOf(d.err, Unreachable)
	if errors.Is(d.err, syscall.EACCES) && d.addr.Is6() {
		// A firewall on the way says "administratively prohibited" over IPv6, which the kernel reports with the error
		// of a refusal of its own. The host itself refuses when it has no route to send by either.
		if _, err := p.r.source(d.addr); err == nil {
			reason = Unreachable
		}
	}
	return nil, failure(reason)
}

// dialled is what became of a connection: the address that answered, or the one whose error counts.
type dialled struct {
	conn net.Conn
	addr netip.Addr
	err  error
}

// race connects to one of addrs as net.Dialer does: to those of the first family in turn, while those of the other
// join after 300 ms or a failure. When none answers, the first family's error counts.
func (p *probe) race(ctx context.Context, policy netguard.Policy, addrs []netip.Addr, port uint16) dialled {
	split := func(is4 bool) []netip.Addr {
		return slices.DeleteFunc(slices.Clone(addrs), func(a netip.Addr) bool { return a.Is4() != is4 })
	}
	first, second := split(addrs[0].Is4()), split(!addrs[0].Is4())
	if len(second) == 0 {
		return p.r.inTurn(ctx, policy, first, port)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	decided := make(chan struct{})
	defer close(decided)
	run := func(list []netip.Addr) <-chan dialled {
		out := make(chan dialled)
		go func() {
			d := dialled{addr: list[0]}
			if err := p.protect("connection", func() error {
				d = p.r.inTurn(ctx, policy, list, port)
				return nil
			}); err != nil {
				d.err = err
			}
			select {
			case out <- d:
			case <-decided:
				if d.conn != nil {
					_ = d.conn.Close()
				}
			}
		}()
		return out
	}
	timer := time.NewTimer(otherFamily)
	defer timer.Stop()
	var firstOut, secondOut <-chan dialled = run(first), nil
	var failed, other *dialled
	for failed == nil || other == nil {
		join := false
		select {
		case d := <-firstOut:
			if d.err == nil {
				return d
			}
			failed, join = &d, true
		case d := <-secondOut:
			if d.err == nil {
				return d
			}
			other = &d
		case <-timer.C:
			join = true
		}
		if join && secondOut == nil {
			secondOut = run(second)
		}
	}
	return *failed
}

// inTurn tries addrs one after the other, each for its share of the time that is left, and answers the first
// connection or the first error.
func (r *Runner) inTurn(ctx context.Context, policy netguard.Policy, addrs []netip.Addr, port uint16) dialled {
	var first dialled
	end, _ := ctx.Deadline()
	for i, a := range addrs {
		share := max(minShare, time.Until(end)/time.Duration(len(addrs)-i))
		one, cancel := context.WithTimeout(ctx, share)
		conn, err := r.connectOne(one, policy, netip.AddrPortFrom(a, port), 0)
		cancel()
		if err == nil {
			return dialled{conn: conn, addr: a}
		}
		if i == 0 {
			first = dialled{addr: a, err: err}
		}
		if ctx.Err() != nil {
			break
		}
	}
	return first
}

// connectOne opens a connection to one address, whose packets may pass hops routers less one, or any number with 0.
// The dialer asks policy itself, with the address it connects to.
func (r *Runner) connectOne(ctx context.Context, policy netguard.Policy, to netip.AddrPort, hops int) (net.Conn, error) {
	return r.dial(ctx, &net.Dialer{ControlContext: func(ctx context.Context, network, address string, c syscall.RawConn) error {
		if err := policy.Control(ctx, network, address, c); err != nil {
			return err
		}
		return limitHops(c, strings.HasSuffix(network, "6"), hops)
	}}, to)
}

func dial(ctx context.Context, d *net.Dialer, to netip.AddrPort) (net.Conn, error) {
	return d.DialContext(ctx, "tcp", to.String())
}

// limitHops sets the hop limit of a socket; 0 leaves it as it is.
func limitHops(c syscall.RawConn, six bool, hops int) error {
	if hops == 0 {
		return nil
	}
	level, option := syscall.IPPROTO_IP, syscall.IP_TTL
	if six {
		level, option = syscall.IPPROTO_IPV6, syscall.IPV6_UNICAST_HOPS
	}
	var err error
	if e := c.Control(func(fd uintptr) { err = syscall.SetsockoptInt(int(fd), level, option, hops) }); e != nil { //nolint:gosec // G115: a file descriptor fits in an int
		return e
	}
	return err
}
