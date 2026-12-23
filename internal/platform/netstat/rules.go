package netstat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/platform/netlink"
)

// Rule is one entry of the kernel's policy routing rule table. A non-zero
// value of Src, Dst, Mark, Proto, SrcPort, DstPort, UID or TOS means the rule
// requires a packet to match that selector.
type Rule struct {
	Family   Family
	Priority uint32
	Table    uint32
	Action   uint8        // FR_ACT_*
	Src, Dst netip.Prefix // zero when the rule has no prefix
	Mark     bool         // FRA_FWMARK or FRA_FWMASK present
	FwMark   uint32       // FRA_FWMARK, the mark it asks for
	Proto    uint8        // FRA_IP_PROTO, 0 when absent
	SrcPort  bool         // FRA_SPORT_RANGE present
	DstPort  bool         // FRA_DPORT_RANGE present
	UID      bool         // FRA_UID_RANGE present
	TOS      bool         // the header's tos byte is non-zero
}

// Rules lists every policy routing rule for one family.
func Rules(family Family) ([]Rule, error) {
	return rulesFrom(family, netlinkRequest)
}

func rulesFrom(family Family, request netlinkDump) ([]Rule, error) {
	af := uint8(unix.AF_INET)
	if family == IPv6 {
		af = unix.AF_INET6
	}
	// struct fib_rule_hdr has the layout of struct rtmsg.
	msgs, err := request(unix.RTM_GETRULE, unix.NLM_F_DUMP, rtMsg(af, 0, 0, 0))
	if errors.Is(err, unix.EAFNOSUPPORT) {
		// The kernel answers EAFNOSUPPORT for a family with no policy
		// routing, such as IPv6 disabled at boot, and that family has no
		// rules.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("netstat: rule dump: %w", err)
	}
	out := make([]Rule, 0, len(msgs))
	for _, m := range msgs {
		r, err := parseRule(m)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// parseRule decodes an RTM_NEWRULE payload: struct fib_rule_hdr, then
// attributes.
func parseRule(m []byte) (Rule, error) {
	if len(m) < unix.SizeofRtMsg {
		return Rule{}, fmt.Errorf("netstat: rule message of %d bytes", len(m))
	}
	family := IPv4
	if m[0] == unix.AF_INET6 {
		family = IPv6
	}
	dstLen, srcLen := int(m[1]), int(m[2])
	r := Rule{
		Family: family,
		Table:  uint32(m[4]),
		Action: m[7],
		TOS:    m[3] != 0,
	}
	err := netlink.Walk(m[unix.SizeofRtMsg:], func(typ uint16, v []byte) (err error) {
		switch typ {
		case unix.FRA_DST:
			r.Dst, err = rulePrefix(v, dstLen)
		case unix.FRA_SRC:
			r.Src, err = rulePrefix(v, srcLen)
		case unix.FRA_PRIORITY:
			if len(v) == 4 {
				r.Priority = binary.NativeEndian.Uint32(v)
			}
		case unix.FRA_TABLE:
			if len(v) == 4 {
				r.Table = binary.NativeEndian.Uint32(v)
			}
		case unix.FRA_FWMARK:
			r.Mark = true
			if len(v) == 4 {
				r.FwMark = binary.NativeEndian.Uint32(v)
			}
		case unix.FRA_FWMASK:
			r.Mark = true
		case unix.FRA_IP_PROTO:
			if len(v) == 1 {
				r.Proto = v[0]
			}
		case unix.FRA_SPORT_RANGE:
			r.SrcPort = true
		case unix.FRA_DPORT_RANGE:
			r.DstPort = true
		case unix.FRA_UID_RANGE:
			r.UID = true
		}
		return err
	})
	if err != nil {
		return Rule{}, fmt.Errorf("netstat: rule: %w", err)
	}
	return r, nil
}

func rulePrefix(b []byte, bits int) (netip.Prefix, error) {
	addr, ok := netip.AddrFromSlice(b)
	if !ok {
		return netip.Prefix{}, fmt.Errorf("prefix of %d bytes", len(b))
	}
	p, err := addr.Prefix(bits)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("prefix %s/%d: %w", addr, bits, err)
	}
	return p, nil
}
