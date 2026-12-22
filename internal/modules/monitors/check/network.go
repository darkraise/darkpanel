package check

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/netguard"
)

const (
	nearHops = 3 // passes two routers
	nearTime = 1500 * time.Millisecond
	nearFor  = 24 * time.Hour
	maxNear  = 500
)

// proximity is what the last test of an address found.
type proximity struct {
	near  bool // to be read when known is closed
	until time.Time
	known chan struct{}
}

// source is the address this host sends to a from. The socket it opens for that sends nothing.
func source(a netip.Addr) (netip.Addr, error) {
	c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(a, 9)))
	if err != nil {
		return netip.Addr{}, err
	}
	defer func() { _ = c.Close() }()
	return c.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap(), nil
}

// networks holds each address of this host with the size of its network.
func networks() ([]netip.Prefix, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	out := make([]netip.Prefix, 0, len(addrs))
	for _, a := range addrs {
		if n, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, n)
		}
	}
	return out, nil
}

// network names the network of the address the check went to: local when it is one of this host, and nearby for a
// public one that is at most two routers away, such as that of a site the router leads back inside. Those answer
// without the internet. An address is tested once a day, and only after a check that passed: a router whose line is
// down can answer for any address, and would seem to be the neighbour of all of them.
func (p *probe) network(batch context.Context, passed bool) string {
	a := p.at.Addr()
	network := netguard.Network(a)
	own, _ := p.networks()
	if slices.ContainsFunc(own, func(n netip.Prefix) bool { return n.Addr() == a }) {
		return "local"
	}
	if network == "public" && p.nearby(batch, a, passed) {
		return "nearby"
	}
	return network
}

// nearby reports whether a is near. Of the checks that need to know at the same moment one asks, and the others wait
// for its answer.
func (p *probe) nearby(batch context.Context, a netip.Addr, passed bool) bool {
	r, now := p.r, time.Now()
	r.mu.Lock()
	last := r.near[a]
	ask := passed && (last == nil || !now.Before(last.until))
	if ask {
		last = &proximity{until: now.Add(nearFor), known: make(chan struct{})}
		r.remember(a, last)
	}
	r.mu.Unlock()
	if last == nil {
		return false
	}
	if !ask {
		select {
		case <-last.known:
			return last.near
		case <-batch.Done():
			return false
		}
	}
	defer close(last.known)
	ctx, cancel := context.WithTimeout(batch, nearTime)
	defer cancel()
	last.near = r.within(ctx, p)
	if batch.Err() != nil { // cut short, so nothing is known
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.near, a)
	}
	return last.near
}

// remember notes p for a; the caller holds mu. A full list loses what is out of date, or else any one entry.
func (r *Runner) remember(a netip.Addr, p *proximity) {
	if len(r.near) >= maxNear {
		for old, known := range r.near {
			if time.Now().After(known.until) {
				delete(r.near, old)
			}
		}
		for old := range r.near {
			if len(r.near) < maxNear {
				break
			}
			delete(r.near, old)
		}
	}
	r.near[a] = p
}

// withinTwoRouters asks the address of p once more, with packets that pass two routers only.
func withinTwoRouters(ctx context.Context, p *probe) bool {
	if p.check.Kind == KindPing {
		_, err := p.r.echo(ctx, p.at.Addr(), 1, nearHops)
		return err == nil
	}
	conn, err := p.r.connectOne(ctx, netguard.Named, p.at, nearHops)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
