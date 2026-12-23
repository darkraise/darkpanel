// Package mesh is what the two halves of the wireguard module share: how a
// network and its parts are named and numbered, what a host of it is to hold,
// the states that hosts, devices and networks are in, and the types of the
// module's actions.
package mesh

import "github.com/darkraise/darkpanel/internal/lazyregexp"

// GuardLockout is the guard of the changes that may end the caller's own way to
// the panel. The dispatcher tells an action that declares it who uses the panel
// and where the agents come from.
const GuardLockout = "wireguard.lockout"

// The limits of the networks of one controller.
const (
	MaxNetworks     = 20
	MaxHostNetworks = 8   // that one host is in
	MaxHosts        = 64  // of a network
	MaxDevices      = 100 // of a network
	MaxDeviceHosts  = 8   // that one device is attached to
)

// What the field of a form says when it holds something else.
const (
	WrongName       = "Use up to 12 small letters, digits and dashes, starting with a letter."
	WrongDeviceName = "Use up to 31 small letters, digits and dashes, starting with a letter or digit."
	WrongKey        = "Enter the 44 characters of a WireGuard public key."
)

var (
	// name is short because the interface of a network has it behind wg-, and the
	// kernel takes 15 characters.
	name   = lazyregexp.New(`^[a-z]([a-z0-9-]{0,10}[a-z0-9])?$`)
	device = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,30}$`)
)

// ValidName reports whether a network can have the name s. Its interface, its
// boot unit and its files on a host are named after it.
func ValidName(s string) bool { return name.MatchString(s) }

// ValidDeviceName reports whether a device can have the name s.
func ValidDeviceName(s string) bool { return device.MatchString(s) }

// Interface is the name of the interface that a host has for the network name.
func Interface(name string) string { return "wg-" + name }
