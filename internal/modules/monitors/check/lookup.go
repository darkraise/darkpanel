package check

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/darkraise/darkpanel/internal/netguard"
)

const maxPatience = 2500 * time.Millisecond // with a name server

// addresses returns the addresses of host. A name server has a quarter of the timeout to answer, and the lookup half
// of it. One that gives up sooner, after a single lost query if resolv.conf says so, is repeated when the quarter is
// over.
func (p *probe) addresses(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a.Unmap()}, nil
	}
	patience := min(p.timeout/4, maxPatience)
	again := time.Now().Add(patience)
	lookup, cancel := context.WithTimeout(ctx, 2*patience)
	defer cancel()
	found, err := p.r.lookup(lookup, host, patience)
	if err != nil && !unknownName(err) && sleepUntil(lookup, again) {
		found, err = p.r.lookup(lookup, host, patience)
	}
	var f failure
	switch {
	case err == nil && len(found) > 0:
		for i, a := range found {
			found[i] = a.Unmap()
		}
		return found, nil
	case unknownName(err):
		return nil, failure(NameUnknown)
	case errors.As(err, &f):
		return nil, f
	case ctx.Err() != nil:
		return nil, failure(Timeout)
	}
	return nil, failure(DNSFailed)
}

// unknownName reports whether err is the answer of a name server that the name does not exist.
func unknownName(err error) bool {
	dns, ok := errors.AsType[*net.DNSError](err)
	return ok && dns.IsNotFound
}

// lookupBy returns a lookup that reaches the name servers of this host with dial. A server has patience to answer,
// where Go's resolver gives it five seconds, so that a lost query is sent again and a server that is down leaves time
// for the next one. When ctx ends, what was found until then counts: some servers never answer a question for IPv6.
func lookupBy(dial func(ctx context.Context, network, address string) (net.Conn, error)) func(ctx context.Context, host string, patience time.Duration) ([]netip.Addr, error) {
	return func(ctx context.Context, host string, patience time.Duration) ([]netip.Addr, error) {
		var refused atomic.Bool
		r := &net.Resolver{PreferGo: true, Dial: func(_ context.Context, network, address string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, patience)
			conn, err := dial(ctx, network, address)
			if err != nil {
				cancel()
				note(&refused, err)
				return nil, err
			}
			context.AfterFunc(ctx, func() {
				cancel()
				_ = conn.Close()
			})
			return askOnly(conn, host, &refused), nil
		}}
		// The end of ctx closes every connection and lets no other open, which ends the lookup with what it has.
		found, err := r.LookupNetIP(context.WithoutCancel(ctx), "ip", host)
		if err != nil && !unknownName(err) && refused.Load() {
			return nil, failure(PlaceRefused)
		}
		return found, err
	}
}

// note sets refused when err is one of this host itself.
func note(refused *atomic.Bool, err error) {
	if netguard.Failure(err) == PlaceRefused {
		refused.Store(true)
	}
}

// askOnly lets no question through to a name server but the one for name. Go's resolver goes on with the search list
// of the host when a name does not exist, and a wildcard record there would answer for every name that is gone. It is
// not told to leave the list out, with a dot after the name, because it then names a missing IPv6 address as the
// error although the question for IPv4 got no answer. A name of one label needs the list.
func askOnly(conn net.Conn, name string, refused *atomic.Bool) net.Conn {
	q := asking{Conn: conn, refused: refused, header: 2 + 12}
	if strings.Contains(name, ".") {
		for label := range strings.SplitSeq(name, ".") {
			q.name = append(append(q.name, byte(len(label))), label...) //nolint:gosec // G115: a label has at most 63 bytes
		}
		q.name = append(q.name, 0)
	}
	if packets, ok := conn.(net.PacketConn); ok {
		q.header = 12
		return askingPackets{q, packets}
	}
	return q
}

// asking is a connection to a name server.
type asking struct {
	net.Conn
	refused *atomic.Bool
	header  int    // bytes before the name in a question, with its length over TCP
	name    []byte // each label after its length, and a zero at the end
}

var errOtherName = errors.New("a name of the search list")

func (q asking) Write(question []byte) (int, error) {
	if !bytes.HasPrefix(question[q.header:], q.name) {
		return 0, errOtherName
	}
	n, err := q.Conn.Write(question)
	note(q.refused, err)
	return n, err
}

// askingPackets is asking over UDP, which Go's resolver recognises by the methods of a net.PacketConn.
type askingPackets struct {
	asking
	net.PacketConn
}
