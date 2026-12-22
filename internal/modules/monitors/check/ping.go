package check

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"syscall"
	"time"
)

const (
	echoTries = 3
	echoEvery = time.Second
	echoHead  = 8 // bytes before the body: type, code, checksum, id, number
)

// ping asks one address of the target: the first of IPv4 that this host has a route to, else the first of all.
func (p *probe) ping(ctx context.Context) error {
	addrs, err := p.addresses(ctx, p.target.Host)
	if err != nil {
		return err
	}
	p.at = netip.AddrPortFrom(addrs[0], 0)
	if addrs, _, err = p.allowed(netip.Addr{}, addrs); err != nil {
		return err
	}
	a := addrs[max(0, slices.IndexFunc(addrs, func(a netip.Addr) bool {
		_, err := p.r.source(a)
		return a.Is4() && err == nil
	}))]
	p.at = netip.AddrPortFrom(a, 0)
	took, err := p.r.echo(ctx, a, echoTries, 0)
	if err != nil {
		return err
	}
	p.res.Ms = milliseconds(took)
	return nil
}

// echo sends up to tries echo requests, one each second, and returns how long the first answer took. Their packets
// may pass hops routers less one, or any number with 0.
func (r *Runner) echo(ctx context.Context, a netip.Addr, tries, hops int) (time.Duration, error) {
	network := "ip4:icmp"
	if a.Is6() {
		network = "ip6:ipv6-icmp"
	}
	conn, err := r.packets(ctx, network, hops)
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		return 0, failure(CannotPing)
	}
	if err != nil {
		return 0, failure(reasonOf(err, Unreachable))
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	m := echoMessage{six: a.Is6()}
	_, _ = rand.Read(m.id[:])
	_, _ = rand.Read(m.body[:])
	end, limited := ctx.Deadline()
	var sent []time.Time
	packet := make([]byte, 1500)
	for {
		wait := time.Time{} // until ctx ends
		if now := time.Now(); len(sent) < tries && (!limited || now.Before(end)) {
			if _, err := conn.WriteTo(m.request(len(sent)), &net.IPAddr{IP: a.AsSlice()}); err != nil {
				return 0, failure(reasonOf(err, Unreachable))
			}
			sent, wait = append(sent, now), now.Add(echoEvery)
		}
		_ = conn.SetReadDeadline(wait)
		if ctx.Err() != nil { // asked after the deadline was set, so that it cannot replace the one of stop
			return 0, failure(Timeout)
		}
		for {
			n, from, err := conn.ReadFrom(packet)
			if errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
			if err != nil {
				return 0, failure(reasonOf(err, Unreachable))
			}
			if ip, ok := from.(*net.IPAddr); !ok || !sameIP(ip.IP, a) {
				continue
			}
			if number, ok := parseEcho(packet[:n], m); ok && number < len(sent) {
				return time.Since(sent[number]), nil
			}
		}
	}
}

func sameIP(ip net.IP, a netip.Addr) bool {
	b, ok := netip.AddrFromSlice(ip)
	return ok && b.Unmap() == a
}

// openPackets opens a raw socket that sees every ICMP packet of the host.
func openPackets(ctx context.Context, network string, hops int) (net.PacketConn, error) {
	six := network != "ip4:icmp"
	address := "0.0.0.0"
	if six {
		address = "::"
	}
	c := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error { return limitHops(c, six, hops) }}
	return c.ListenPacket(ctx, network, address)
}

// echoMessage is what the requests of one ping have in common.
type echoMessage struct {
	six  bool
	id   [2]byte
	body [16]byte
}

// request is the echo request with that number.
func (m echoMessage) request(number int) []byte {
	b := make([]byte, echoHead, echoHead+len(m.body))
	b[0] = 8
	if m.six {
		b[0] = 128
	}
	copy(b[4:], m.id[:])
	binary.BigEndian.PutUint16(b[6:], uint16(number)) //nolint:gosec // G115: at most echoTries
	b = append(b, m.body[:]...)
	if !m.six { // for IPv6 the kernel fills it in
		binary.BigEndian.PutUint16(b[2:], checksum(b))
	}
	return b
}

// checksum is the one of RFC 1071, for a message with an even number of bytes.
func checksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum) //nolint:gosec // G115: folded to 16 bits above
}

// parseEcho reads the number of the request that packet answers. Any other packet, an answer to somebody else's
// request included, is refused.
func parseEcho(packet []byte, m echoMessage) (number int, ok bool) {
	reply := byte(0)
	if m.six {
		reply = 129
	}
	if len(packet) != echoHead+len(m.body) || packet[0] != reply || packet[1] != 0 ||
		!bytes.Equal(packet[4:6], m.id[:]) || !bytes.Equal(packet[echoHead:], m.body[:]) {
		return 0, false
	}
	return int(binary.BigEndian.Uint16(packet[6:])), true
}
