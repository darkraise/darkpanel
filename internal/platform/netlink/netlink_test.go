package netlink

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// message frames payload as one netlink message of type typ.
func message(typ uint16, seq uint32, payload []byte) []byte {
	b := make([]byte, unix.SizeofNlMsghdr, unix.SizeofNlMsghdr+len(payload))
	binary.NativeEndian.PutUint32(b[0:], uint32(unix.SizeofNlMsghdr+len(payload))) //nolint:gosec // G115: test payloads are a few bytes
	binary.NativeEndian.PutUint16(b[4:], typ)
	binary.NativeEndian.PutUint32(b[8:], seq)
	b = append(b, payload...)
	return append(b, make([]byte, align(len(b))-len(b))...)
}

// failure is the payload of an error message with errno.
func failure(errno unix.Errno) []byte {
	return binary.NativeEndian.AppendUint32(nil, uint32(-int32(errno))) //nolint:gosec // G115: encodes the negative errno the kernel sends
}

func TestParse(t *testing.T) {
	a := message(unix.RTM_NEWROUTE, 1, []byte{1, 2, 3})
	b := message(unix.RTM_NEWROUTE, 1, []byte{4, 5, 6, 7})
	msgs, done, err := parse(append(a, b...), 1)
	if err != nil || done || len(msgs) != 2 || !slices.Equal(msgs[0], []byte{1, 2, 3}) || !slices.Equal(msgs[1], []byte{4, 5, 6, 7}) {
		t.Fatalf("messages = %v, done %v, %v", msgs, done, err)
	}
	if _, done, err := parse(message(unix.NLMSG_DONE, 1, []byte{0, 0, 0, 0}), 1); err != nil || !done {
		t.Fatalf("done = %v, %v", done, err)
	}
	if _, _, err := parse(message(unix.NLMSG_ERROR, 1, failure(unix.ENETUNREACH)), 1); !errors.Is(err, unix.ENETUNREACH) {
		t.Fatalf("error message = %v", err)
	}
	if _, done, err := parse(message(unix.NLMSG_ERROR, 1, make([]byte, 20)), 1); err != nil || !done {
		t.Fatalf("acknowledgement = %v, %v", done, err)
	}
	for name, bad := range map[string][]byte{
		"short":       {1, 0, 0},
		"overlong":    message(unix.RTM_NEWROUTE, 1, []byte{1})[:12+4],
		"wrong seq":   message(unix.RTM_NEWROUTE, 9, []byte{1}),
		"short error": message(unix.NLMSG_ERROR, 1, []byte{1}),
	} {
		if _, _, err := parse(bad, 1); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestParseDoneStatus(t *testing.T) {
	msgs, done, err := parse(append(message(unix.RTM_NEWROUTE, 1, []byte{1}), message(unix.NLMSG_DONE, 1, failure(unix.EINTR))...), 1)
	if !errors.Is(err, unix.EINTR) || done || msgs != nil {
		t.Fatalf("a dump that ended with an errno = %v, done %v, messages %v; want the errno and no partial table", err, done, msgs)
	}
}

func TestParseInterrupted(t *testing.T) {
	for name, typ := range map[string]uint16{"data": unix.RTM_NEWROUTE, "done": unix.NLMSG_DONE} {
		m := message(typ, 1, []byte{0, 0, 0, 0})
		binary.NativeEndian.PutUint16(m[6:], unix.NLM_F_MULTI|unix.NLM_F_DUMP_INTR)
		if _, _, err := parse(m, 1); !errors.Is(err, errInterrupted) {
			t.Errorf("%s message flagged as an inconsistent dump: err = %v", name, err)
		}
	}
}

func TestFromKernel(t *testing.T) {
	if !fromKernel(&unix.SockaddrNetlink{Family: unix.AF_NETLINK}) {
		t.Error("the kernel's port id 0 was refused")
	}
	for name, from := range map[string]unix.Sockaddr{
		"another process": &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Pid: 4242},
		"unix address":    &unix.SockaddrUnix{Name: "/tmp/x"},
		"no address":      nil,
	} {
		if fromKernel(from) {
			t.Errorf("%s was accepted as the kernel", name)
		}
	}
}

// fakeSocket answers each receive with the next datagram of answers, or with
// a datagram from another process once they run out, and advances its clock by
// slow for a send and by step per receive.
type fakeSocket struct {
	now     time.Time
	slow    time.Duration
	step    time.Duration
	answers [][]byte
	sent    []byte
	waits   []time.Duration
	recvs   int
	sendErr error
	err     error
}

func (f *fakeSocket) socket() socket {
	return socket{
		send: func(msg []byte) error {
			f.sent = msg
			f.now = f.now.Add(f.slow)
			return f.sendErr
		},
		recv: func(buf []byte) (int, unix.Sockaddr, error) {
			f.recvs++
			f.now = f.now.Add(f.step)
			if f.err != nil {
				return 0, nil, f.err
			}
			if len(f.answers) == 0 {
				return copy(buf, message(unix.RTM_NEWROUTE, 7, []byte{9})), &unix.SockaddrNetlink{Pid: 4242}, nil
			}
			n := copy(buf, f.answers[0])
			f.answers = f.answers[1:]
			return n, &unix.SockaddrNetlink{}, nil
		},
		setWait: func(d time.Duration) error {
			f.waits = append(f.waits, d)
			return nil
		},
		now: func() time.Time { return f.now },
	}
}

// TestAnswerDeadline: datagrams from another process never extend a request
// past its overall deadline, and every receive waits at most what remains of
// it.
func TestAnswerDeadline(t *testing.T) {
	t0 := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	f := &fakeSocket{now: t0, step: 1500 * time.Millisecond}
	_, err := f.socket().answer(7, false, t0.Add(timeout))
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline error", err)
	}
	if f.recvs != 4 {
		t.Errorf("%d receives, want 4 within %s", f.recvs, timeout)
	}
	want := []time.Duration{5 * time.Second, 3500 * time.Millisecond, 2 * time.Second, 500 * time.Millisecond}
	if !slices.Equal(f.waits, want) {
		t.Errorf("receive timeouts %v, want %v", f.waits, want)
	}

	// The socket's own timeout ends the request the same way.
	f = &fakeSocket{now: t0, err: unix.EAGAIN}
	if _, err := f.socket().answer(7, false, t0.Add(timeout)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a receive timeout: err = %v, want a deadline error", err)
	}
	f = &fakeSocket{now: t0, err: unix.EBADF}
	if _, err := f.socket().answer(7, false, t0.Add(timeout)); !errors.Is(err, unix.EBADF) || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a failed receive: err = %v, want EBADF", err)
	}
}

func TestAnswer(t *testing.T) {
	t0 := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	// One answer; the foreign datagram before it is skipped.
	f := &fakeSocket{now: t0, step: time.Second, answers: [][]byte{message(unix.RTM_NEWROUTE, 7, []byte{1, 2})}}
	s := f.socket()
	recv := s.recv
	foreign := true
	s.recv = func(buf []byte) (int, unix.Sockaddr, error) {
		if foreign {
			foreign = false
			f.now = f.now.Add(f.step)
			return copy(buf, message(unix.RTM_NEWROUTE, 7, []byte{9})), &unix.SockaddrNetlink{Pid: 1}, nil
		}
		return recv(buf)
	}
	msgs, err := s.answer(7, false, t0.Add(timeout))
	if err != nil || len(msgs) != 1 || !slices.Equal(msgs[0], []byte{1, 2}) {
		t.Fatalf("answer = %v, %v", msgs, err)
	}
	// A dump reads until NLMSG_DONE.
	f = &fakeSocket{now: t0, step: time.Second, answers: [][]byte{
		message(unix.RTM_NEWROUTE, 7, []byte{1}), message(unix.RTM_NEWROUTE, 7, []byte{2}),
		message(unix.NLMSG_DONE, 7, []byte{0, 0, 0, 0}),
	}}
	msgs, err = f.socket().answer(7, true, t0.Add(timeout))
	if err != nil || len(msgs) != 2 {
		t.Fatalf("dump = %v, %v", msgs, err)
	}
	// A change is answered by its acknowledgement alone.
	f = &fakeSocket{now: t0, step: time.Second, answers: [][]byte{message(unix.NLMSG_ERROR, 7, failure(0))}}
	if msgs, err = f.socket().answer(7, false, t0.Add(timeout)); err != nil || len(msgs) != 0 || f.recvs != 1 {
		t.Fatalf("a change = %v, %v after %d receives, want nothing after one", msgs, err, f.recvs)
	}
}

// TestExchange: the kernel makes a change within the send, so a send that takes
// longer than the whole wait for an answer still gets one.
func TestExchange(t *testing.T) {
	msg := message(unix.RTM_NEWLINK, 7, []byte{1})
	f := &fakeSocket{slow: 2 * timeout, step: time.Second, answers: [][]byte{message(unix.NLMSG_ERROR, 7, failure(0))}}
	if _, err := f.socket().exchange(msg, 7, false); err != nil || !slices.Equal(f.waits, []time.Duration{timeout}) || !bytes.Equal(f.sent, msg) {
		t.Errorf("a slow send: %v after waits of %v, want no error and the whole %s for the answer", err, f.waits, timeout)
	}
	f = &fakeSocket{sendErr: unix.ENOBUFS, err: unix.EBADF}
	if _, err := f.socket().exchange(msg, 7, false); !errors.Is(err, unix.ENOBUFS) || f.recvs != 0 {
		t.Errorf("a failed send: %v after %d receives, want ENOBUFS after none", err, f.recvs)
	}
}

// TestRequestTooLong: an attribute whose length does not fit into 16 bits
// would reach the kernel as a shorter one. No protocol has the number -1, so
// nothing is asked of the kernel here.
func TestRequestTooLong(t *testing.T) {
	const most = 1<<16 - unix.SizeofNlMsghdr - unix.SizeofNlMsgerr
	if _, err := Request(-1, unix.RTM_NEWLINK, 0, make([]byte, most)); !errors.Is(err, unix.EPROTONOSUPPORT) {
		t.Errorf("a request of %d bytes: %v, want it to be sent", most, err)
	}
	for _, body := range [][]byte{make([]byte, most+1), Attr(1, make([]byte, 1<<16))} {
		if _, err := Request(-1, unix.RTM_NEWLINK, 0, body); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d bytes is too long", len(body))) {
			t.Errorf("a request of %d bytes: %v, want it refused for its length", len(body), err)
		}
	}
}

func TestRetry(t *testing.T) {
	msgs := [][]byte{{1}}
	other := errors.New("netlink: receive: boom")
	for _, tt := range []struct {
		name  string
		seq   []error // the outcome of each try in turn, nil for a complete one
		calls int
		want  error
	}{
		{"a complete dump", []error{nil}, 1, nil},
		{"interrupted once", []error{errInterrupted, nil}, 2, nil},
		{"interrupted twice", []error{errInterrupted, errInterrupted, nil}, 3, nil},
		{"interrupted on every attempt", []error{errInterrupted, errInterrupted, errInterrupted, nil}, 3, errInterrupted},
		{"another error is not retried", []error{other, nil}, 1, other},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			got, err := retry(func() ([][]byte, error) {
				e := tt.seq[calls]
				calls++
				if e != nil {
					return nil, e
				}
				return msgs, nil
			})
			if !errors.Is(err, tt.want) || calls != tt.calls {
				t.Fatalf("retry = %v after %d calls, want %v after %d", err, calls, tt.want, tt.calls)
			}
			if tt.want == nil && !slices.EqualFunc(got, msgs, slices.Equal) {
				t.Errorf("retry = %v, want %v", got, msgs)
			}
		})
	}
}

// native writes one attribute's header as the kernel does, for a value of n
// bytes.
func native(n int, typ uint16) []byte {
	b := binary.NativeEndian.AppendUint16(nil, uint16(4+n)) //nolint:gosec // G115: test values are a few bytes
	return binary.NativeEndian.AppendUint16(b, typ)
}

func TestAttr(t *testing.T) {
	want := append(native(5, 3), 'h', 'e', 'l', 'l', 'o', 0, 0, 0)
	if got := Attr(3, []byte("hello")); !bytes.Equal(got, want) {
		t.Errorf("Attr = %v, want %v, padded to 4 bytes with a length that leaves the padding out", got, want)
	}
	if got := Attr(3, nil); !bytes.Equal(got, native(0, 3)) {
		t.Errorf("an attribute without a value = %v", got)
	}
	want = append(native(16, 8|unix.NLA_F_NESTED), slices.Concat(Attr(1, []byte{1}), Attr(2, []byte{2}))...)
	if got := Nest(8, Attr(1, []byte{1}), Attr(2, []byte{2})); !bytes.Equal(got, want) {
		t.Errorf("Nest = %v, want %v", got, want)
	}
}

func TestWalk(t *testing.T) {
	type attr struct {
		typ   uint16
		value string
	}
	list := func(b []byte) (got []attr, err error) {
		err = Walk(b, func(typ uint16, payload []byte) error {
			got = append(got, attr{typ, string(payload)})
			return nil
		})
		return got, err
	}
	b := slices.Concat(Attr(1, []byte("abc")), Attr(2|unix.NLA_F_NESTED, nil), Attr(3|unix.NLA_F_NET_BYTEORDER, []byte("d")))
	want := []attr{{1, "abc"}, {2, ""}, {3, "d"}}
	if got, err := list(b); err != nil || !slices.Equal(got, want) {
		t.Errorf("Walk = %v, %v; want %v, without the flags of the types", got, err, want)
	}
	// The kernel leaves the last attribute of a message unpadded.
	if got, err := list(b[:len(b)-3]); err != nil || !slices.Equal(got, want) {
		t.Errorf("without the last padding = %v, %v; want %v", got, err, want)
	}
	for name, bad := range map[string][]byte{
		"longer than the rest":      append(Attr(1, nil), native(1, 2)...),
		"shorter than its own head": append(Attr(1, nil), 2, 0, 2, 0),
	} {
		if got, err := list(bad); err == nil || len(got) != 1 {
			t.Errorf("an attribute %s: %v, %v; want an error after the first one", name, got, err)
		}
	}
	boom := errors.New("boom")
	calls := 0
	if err := Walk(b, func(uint16, []byte) error { calls++; return boom }); !errors.Is(err, boom) || calls != 1 {
		t.Errorf("Walk = %v after %d calls, want the callback's error after the first", err, calls)
	}
}
