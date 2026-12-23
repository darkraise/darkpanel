// Package netlink talks to the kernel over netlink: Request sends one request
// and reads its answer, and Attr, Nest and Walk write and read the attributes
// that both are made of.
package netlink

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

// timeout bounds the wait for the whole answer to one request, however many
// datagrams from other senders arrive meanwhile.
const timeout = 5 * time.Second

// errTimeout is a request whose answer did not complete within timeout.
var errTimeout = fmt.Errorf("netlink: no answer within %s: %w", timeout, os.ErrDeadlineExceeded)

// errInterrupted is a dump that the kernel flags as inconsistent, because what
// it lists changed while it was being read.
var errInterrupted = errors.New("netlink: dump interrupted by a concurrent change")

// dumpAttempts is how many times an interrupted dump is tried.
const dumpAttempts = 3

// maxMessage is the longest message that is sent or read.
const maxMessage = 1 << 16

// Request sends one request of type typ to protocol, such as
// unix.NETLINK_ROUTE, and returns the payloads of its answer: one message, or
// every message of a dump, which is made again when it was interrupted. A
// request that changes something is answered only with unix.NLM_F_ACK among
// its flags, and then with no payload. An error message is returned as its
// errno.
func Request(protocol int, typ, flags uint16, body []byte) ([][]byte, error) {
	return retry(func() ([][]byte, error) { return request(protocol, typ, flags, body) })
}

// retry runs dump again while the kernel reports it as interrupted, and
// returns the last result.
func retry(dump func() ([][]byte, error)) ([][]byte, error) {
	var msgs [][]byte
	var err error
	for range dumpAttempts {
		msgs, err = dump()
		if !errors.Is(err, errInterrupted) {
			return msgs, err
		}
	}
	return msgs, err
}

func request(protocol int, typ, flags uint16, body []byte) ([][]byte, error) {
	// The kernel repeats a change that it refuses behind the reason, and both
	// have to fit. An attribute that is longer than its length can say does
	// not.
	if unix.SizeofNlMsghdr+unix.SizeofNlMsgerr+len(body) > maxMessage {
		return nil, fmt.Errorf("netlink: a request of %d bytes is too long", len(body))
	}
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, protocol)
	if err != nil {
		return nil, fmt.Errorf("netlink: socket: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, fmt.Errorf("netlink: bind: %w", err)
	}
	// A random sequence number keeps another local process from predicting
	// the one that identifies this request's answer.
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, fmt.Errorf("netlink: sequence: %w", err)
	}
	seq := binary.NativeEndian.Uint32(rnd[:])
	msg := make([]byte, unix.SizeofNlMsghdr, unix.SizeofNlMsghdr+len(body))
	binary.NativeEndian.PutUint32(msg[0:], uint32(unix.SizeofNlMsghdr+len(body))) //nolint:gosec // G115: at most maxMessage
	binary.NativeEndian.PutUint16(msg[4:], typ)
	binary.NativeEndian.PutUint16(msg[6:], unix.NLM_F_REQUEST|flags)
	binary.NativeEndian.PutUint32(msg[8:], seq)
	s := socket{
		send: func(msg []byte) error {
			return unix.Sendto(fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK})
		},
		recv: func(buf []byte) (int, unix.Sockaddr, error) { return unix.Recvfrom(fd, buf, 0) },
		setWait: func(d time.Duration) error {
			// NsecToTimeval rounds up to a microsecond, so a positive wait
			// never becomes the zero timeout, which would block forever.
			tv := unix.NsecToTimeval(d.Nanoseconds())
			return unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
		},
		now: time.Now,
	}
	return s.exchange(append(msg, body...), seq, flags&unix.NLM_F_DUMP != 0)
}

// socket is an open netlink socket: send sends a datagram, recv reads one,
// setWait sets how long the next recv may wait, and now is the clock. Tests
// replace all four.
type socket struct {
	send    func(msg []byte) error
	recv    func(buf []byte) (int, unix.Sockaddr, error)
	setWait func(time.Duration) error
	now     func() time.Time
}

// exchange sends msg, the request seq, and returns its answer. The kernel
// carries a change out within the send, however long that takes, such as while
// it loads a module. The time for the answer starts after it, or a change that
// was made would be reported as failed.
func (s socket) exchange(msg []byte, seq uint32, dump bool) ([][]byte, error) {
	if err := s.send(msg); err != nil {
		return nil, fmt.Errorf("netlink: send: %w", err)
	}
	return s.answer(seq, dump, s.now().Add(timeout))
}

// answer reads the datagrams answering request seq until the answer is
// complete. Each read waits only for what remains until deadline, because a
// local process that knows the socket's port id can send datagrams, which
// are dropped, and a timeout restarted per read would let it keep the
// request waiting forever.
func (s socket) answer(seq uint32, dump bool, deadline time.Time) ([][]byte, error) {
	var out [][]byte
	buf := make([]byte, maxMessage)
	for {
		wait := deadline.Sub(s.now())
		if wait <= 0 {
			return nil, errTimeout
		}
		if err := s.setWait(wait); err != nil {
			return nil, fmt.Errorf("netlink: set the timeout: %w", err)
		}
		n, from, err := s.recv(buf)
		if errors.Is(err, unix.EAGAIN) {
			return nil, errTimeout
		}
		if err != nil {
			return nil, fmt.Errorf("netlink: receive: %w", err)
		}
		if !fromKernel(from) {
			continue
		}
		msgs, done, err := parse(buf[:n], seq)
		if err != nil {
			return nil, err
		}
		out = append(out, msgs...)
		if done || (!dump && len(out) > 0) {
			return out, nil
		}
	}
}

// fromKernel reports whether a datagram's sender is the kernel, which has
// netlink port id 0. Any other process can unicast datagrams to this socket,
// and its answers must not be taken for the kernel's.
func fromKernel(from unix.Sockaddr) bool {
	sa, ok := from.(*unix.SockaddrNetlink)
	return ok && sa.Pid == 0
}

// parse splits one datagram into message payloads. done reports a NLMSG_DONE
// or a zero error (an acknowledgement); a non-zero error, also in the status a
// NLMSG_DONE carries, is returned as its errno.
func parse(b []byte, seq uint32) (msgs [][]byte, done bool, err error) {
	for len(b) > 0 {
		if len(b) < unix.SizeofNlMsghdr {
			return nil, false, fmt.Errorf("netlink: header of %d bytes", len(b))
		}
		l := int(binary.NativeEndian.Uint32(b[0:]))
		typ := binary.NativeEndian.Uint16(b[4:])
		flags := binary.NativeEndian.Uint16(b[6:])
		if l < unix.SizeofNlMsghdr || l > len(b) {
			return nil, false, fmt.Errorf("netlink: message of length %d in %d bytes", l, len(b))
		}
		payload := b[unix.SizeofNlMsghdr:l]
		if got := binary.NativeEndian.Uint32(b[8:]); got != seq {
			return nil, false, fmt.Errorf("netlink: answer with sequence %d, want %d", got, seq)
		}
		if flags&unix.NLM_F_DUMP_INTR != 0 {
			return nil, false, errInterrupted
		}
		switch typ {
		case unix.NLMSG_DONE:
			if len(payload) >= 4 {
				if code := int32(binary.NativeEndian.Uint32(payload)); code != 0 { //nolint:gosec // G115: the status field is a signed errno
					return nil, false, unix.Errno(-code) //nolint:gosec // G115: the kernel sends a negative errno
				}
			}
			return msgs, true, nil
		case unix.NLMSG_ERROR:
			if len(payload) < 4 {
				return nil, false, errors.New("netlink: truncated error message")
			}
			if code := int32(binary.NativeEndian.Uint32(payload)); code != 0 { //nolint:gosec // G115: the error field is a signed errno
				return nil, false, unix.Errno(-code) //nolint:gosec // G115: the kernel sends a negative errno
			}
			return msgs, true, nil
		default:
			msgs = append(msgs, append([]byte(nil), payload...))
		}
		b = b[min(align(l), len(b)):]
	}
	return msgs, false, nil
}

// Attr encodes one attribute, padded to 4 bytes. Its length is a 16-bit
// number; Request refuses a body with a payload that is longer.
func Attr(typ uint16, payload []byte) []byte {
	n := unix.SizeofNlAttr + len(payload)
	b := make([]byte, align(n))
	binary.NativeEndian.PutUint16(b[0:], uint16(n)) //nolint:gosec // G115: Request refuses what does not fit
	binary.NativeEndian.PutUint16(b[2:], typ)
	copy(b[unix.SizeofNlAttr:], payload)
	return b
}

// Nest encodes an attribute that holds others.
func Nest(typ uint16, parts ...[]byte) []byte {
	return Attr(typ|unix.NLA_F_NESTED, slices.Concat(parts...))
}

// Walk calls f with the type, without its flags, and the value of each
// attribute in b. It ends at f's first error.
func Walk(b []byte, f func(typ uint16, payload []byte) error) error {
	for len(b) >= unix.SizeofNlAttr {
		l := int(binary.NativeEndian.Uint16(b[0:]))
		if l < unix.SizeofNlAttr || l > len(b) {
			return fmt.Errorf("netlink: attribute of length %d in %d bytes", l, len(b))
		}
		typ := binary.NativeEndian.Uint16(b[2:]) &^ (unix.NLA_F_NESTED | unix.NLA_F_NET_BYTEORDER)
		if err := f(typ, b[unix.SizeofNlAttr:l]); err != nil {
			return err
		}
		b = b[min(align(l), len(b)):]
	}
	return nil
}

// align rounds a length up to netlink's 4 bytes.
func align(n int) int { return (n + 3) &^ 3 }
