package netlink

import (
	"encoding/binary"
	"testing"

	"golang.org/x/sys/unix"
)

// FuzzParse feeds one datagram to parse, and its messages and the datagram
// itself to Walk: neither may panic, an error returns no messages, and every
// message and every attribute is no longer than what it came in.
func FuzzParse(f *testing.F) {
	route := append(make([]byte, unix.SizeofRtMsg), Attr(unix.RTA_DST, []byte{192, 0, 2, 0})...)
	f.Add(append(message(unix.RTM_NEWROUTE, 7, route), message(unix.NLMSG_DONE, 7, failure(0))...))
	f.Add(message(unix.NLMSG_ERROR, 7, failure(unix.ENETUNREACH)))
	f.Add(message(unix.RTM_NEWROUTE, 7, Nest(8, Attr(1, []byte{1}), Attr(9, []byte{2, 3}))))
	f.Add(append(Attr(1, []byte{1}), 0xff, 0, 1, 0))
	f.Add([]byte{1, 2, 3})
	f.Fuzz(func(t *testing.T, b []byte) {
		walk := func(m []byte) {
			_ = Walk(m, func(typ uint16, payload []byte) error {
				if len(payload)+unix.SizeofNlAttr > len(m) || typ&(unix.NLA_F_NESTED|unix.NLA_F_NET_BYTEORDER) != 0 {
					t.Fatalf("attribute %#x of %d bytes in %d", typ, len(payload), len(m))
				}
				return nil
			})
		}
		walk(b)
		var seq uint32
		if len(b) >= unix.SizeofNlMsghdr {
			seq = binary.NativeEndian.Uint32(b[8:])
		}
		msgs, done, err := parse(b, seq)
		if err != nil && (msgs != nil || done) {
			t.Fatalf("%d messages, done %t with the error %v", len(msgs), done, err)
		}
		for _, m := range msgs {
			if len(m)+unix.SizeofNlMsghdr > len(b) {
				t.Fatalf("message of %d bytes in a datagram of %d", len(m), len(b))
			}
			walk(m)
		}
	})
}
