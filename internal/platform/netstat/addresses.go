package netstat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"

	"golang.org/x/sys/unix"
)

// Address is an address of an interface. The marks are those of IPv6 only:
// IPv4 uses the bit of Temporary for a second address of a network, and an
// IPv4 address that is no source for new connections is as good as any other.
type Address struct {
	Iface      string // "" when the interface vanished before its name was read
	Prefix     netip.Prefix
	Temporary  bool // a privacy address, which another one soon replaces
	Deprecated bool // still valid, but about to go
	Tentative  bool // not in use yet, or found to be taken by another host
}

// Addresses lists the addresses of every interface, up or down.
func Addresses() ([]Address, error) {
	return addressesFrom(netlinkRequest)
}

func addressesFrom(request netlinkDump) ([]Address, error) {
	msgs, err := retryDump(func() ([][]byte, error) {
		return request(unix.RTM_GETADDR, unix.NLM_F_DUMP, make([]byte, unix.SizeofIfAddrmsg))
	})
	if err != nil {
		return nil, fmt.Errorf("netstat: address dump: %w", err)
	}
	names, err := ifaceNames()
	if err != nil {
		return nil, err
	}
	out := make([]Address, 0, len(msgs))
	for _, m := range msgs {
		a, index, err := parseAddress(m)
		if err != nil {
			return nil, err
		}
		if !a.Prefix.IsValid() {
			continue
		}
		a.Iface = names[index]
		out = append(out, a)
	}
	return out, nil
}

// parseAddress decodes an RTM_NEWADDR payload: struct ifaddrmsg, then
// attributes. It answers the address without its interface's name, and the
// interface's index; an address of a family other than IPv4 and IPv6 is a
// zero Address.
func parseAddress(m []byte) (Address, int, error) {
	if len(m) < unix.SizeofIfAddrmsg {
		return Address{}, 0, fmt.Errorf("netstat: address message of %d bytes", len(m))
	}
	family, prefixLen, flags := m[0], int(m[1]), m[2]
	index := int(binary.NativeEndian.Uint32(m[4:]))
	if family != unix.AF_INET && family != unix.AF_INET6 {
		return Address{}, index, nil
	}
	// On a link between two hosts IFA_ADDRESS is the other end, and the own
	// address is in IFA_LOCAL. IPv6 sends IFA_LOCAL on such a link only.
	var address, local netip.Addr
	attrs := m[unix.SizeofIfAddrmsg:]
	for len(attrs) >= unix.SizeofRtAttr {
		l := int(binary.NativeEndian.Uint16(attrs[0:]))
		typ := binary.NativeEndian.Uint16(attrs[2:])
		if l < unix.SizeofRtAttr || l > len(attrs) {
			return Address{}, 0, fmt.Errorf("netstat: address attribute of length %d in %d bytes", l, len(attrs))
		}
		v := attrs[unix.SizeofRtAttr:l]
		switch typ {
		case unix.IFA_ADDRESS:
			address, _ = netip.AddrFromSlice(v)
		case unix.IFA_LOCAL:
			local, _ = netip.AddrFromSlice(v)
		}
		attrs = attrs[min(nlAlign(l), len(attrs)):]
	}
	if !local.IsValid() {
		local = address
	}
	if !local.IsValid() || local.Is4() != (family == unix.AF_INET) {
		return Address{}, 0, errors.New("netstat: address message without an address of its family")
	}
	a := Address{Prefix: netip.PrefixFrom(local, prefixLen)}
	if !a.Prefix.IsValid() {
		return Address{}, 0, fmt.Errorf("netstat: address %s with a prefix of %d bits", local, prefixLen)
	}
	if family == unix.AF_INET6 {
		a.Temporary = flags&unix.IFA_F_TEMPORARY != 0
		a.Deprecated = flags&unix.IFA_F_DEPRECATED != 0
		a.Tentative = flags&unix.IFA_F_TENTATIVE != 0
	}
	return a, index, nil
}
