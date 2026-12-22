// Package netguard holds the rules for the addresses Darkpanel connects to because someone named them: which are
// allowed, checked at the moment of the dial, what network an address belongs to, and what a failed connection means.
package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"syscall"
)

// Policy is a rule for the addresses that may be connected to. The zero value is the strictest one.
type Policy int

// The policies. None allows an address with a zone.
const (
	Public      Policy = iota // public addresses only
	Named                     // what an admin names: private, shared and loopback addresses too, but nothing in refused
	NamedPublic               // what Named allows and Network calls public
)

// ErrRefused marks an address that a policy does not allow.
var ErrRefused = errors.New("netguard: address refused")

// special holds the ranges that reach internal networks and that netip.Addr's own predicates do not cover: shared
// CGNAT space (RFC 6598), the IPv4 special-purpose forms, the IPv6 forms that carry an IPv4 address or tunnel to one,
// and deprecated site-local space.
var special = prefixes(
	"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4",
	"::/96", "::ffff:0:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "2001::/32", "2002::/16", "fec0::/10",
)

// refused holds what nobody may name: this-network, link-local, multicast and reserved addresses, the IPv6 forms that
// hide an IPv4 address or tunnel to one, and the services that hand a cloud server its credentials. Those are in the
// providers' own documents and in the data sources of cloud-init, all read on 2026-12-22.
var refused = prefixes(
	"0.0.0.0/8", "169.254.0.0/16", "224.0.0.0/3",
	"::/96", "::ffff:0:0:0/96", "64:ff9b:1::/48", "2001::/32", "2002::/16", "fe80::/10", "fec0::/10", "ff00::/8",
	"100.100.100.0/24",       // Alibaba, 100.100.100.200; Tailscale gives no device an address of this range
	"168.63.129.16/32",       // Azure's platform address
	"fd00:ec2::254/128",      // AWS
	"fd00:ec2::23/128",       // AWS, the credentials of EKS pods
	"fd20:ce::254/128",       // Google
	"fd00:c1::a9fe:a9fe/128", // Oracle
	"fd00:42::42/128",        // Scaleway
	"fd00:a9fe:a9fe::1/128",  // Akamai
)

// tailnet holds the ranges Tailscale gives its devices.
var tailnet = prefixes("100.64.0.0/10", "fd7a:115c:a1e0::/48")

// nat64 is the prefix whose addresses carry an IPv4 address in their last four bytes (RFC 6052). A host without IPv4
// behind such a gateway reaches every IPv4 server through it.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

func within(list []netip.Prefix, a netip.Addr) bool {
	return slices.ContainsFunc(list, func(p netip.Prefix) bool { return p.Contains(a) })
}

// carried is the IPv4 address that a, an IPv4-mapped address or one of nat64, stands for, else a itself.
func carried(a netip.Addr) netip.Addr {
	a = a.Unmap()
	if !nat64.Contains(a) {
		return a
	}
	b := a.As16()
	return netip.AddrFrom4([4]byte(b[12:]))
}

// Allows reports whether p allows a connection to a. An IPv4-mapped address is judged as IPv4, and Named and
// NamedPublic judge one of 64:ff9b::/96 by the IPv4 address it carries.
func (p Policy) Allows(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" {
		return false
	}
	if p == Public {
		a = a.Unmap()
		return !a.IsLoopback() && !a.IsUnspecified() && !a.IsMulticast() && !a.IsLinkLocalUnicast() && !a.IsPrivate() &&
			!within(special, a)
	}
	a = carried(a)
	if within(refused, a) && a != netip.IPv6Loopback() {
		return false
	}
	return p == Named || Network(a) == "public"
}

// Control is a net.Dialer.ControlContext that refuses every address p does not allow with ErrRefused. The dialer
// calls it for each address after the lookup, so a name that changes its answer cannot get past it.
func (p Policy) Control(_ context.Context, _, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !p.Allows(ap.Addr()) {
		return ErrRefused
	}
	return nil
}

// Network is "local" for loopback, "tailnet" for an address of Tailscale's ranges, "public" for one that Public
// allows, else "private". An address of 64:ff9b::/96 counts as the IPv4 address it carries.
func Network(a netip.Addr) string {
	a = carried(a)
	switch {
	case a.IsLoopback():
		return "local"
	case within(tailnet, a):
		return "tailnet"
	case Public.Allows(a):
		return "public"
	}
	return "private"
}

// Failure names what a failed connection means: address_refused for ErrRefused, connection_refused, unreachable,
// timeout, place_refused for an error of this host itself, or "" for anything else. It sees through wrapped errors.
func Failure(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case syscall.ECONNREFUSED:
			return "connection_refused"
		case syscall.ENETUNREACH, syscall.EHOSTUNREACH:
			return "unreachable"
		case syscall.EACCES, syscall.EPERM, syscall.EMFILE, syscall.ENFILE, syscall.EADDRNOTAVAIL, syscall.ENOBUFS, syscall.ENOMEM:
			return "place_refused"
		}
	}
	var netErr net.Error
	switch {
	case errors.Is(err, ErrRefused):
		return "address_refused"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	}
	return ""
}
