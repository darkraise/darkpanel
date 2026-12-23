// Package mesh is what the two halves of the wireguard module share: how a
// network and its parts are named, and the types of the module's actions.
package mesh

import "github.com/darkraise/darkpanel/internal/lazyregexp"

// name is short because the interface of a network has it behind wg-, and the
// kernel takes 15 characters.
var name = lazyregexp.New(`^[a-z]([a-z0-9-]{0,10}[a-z0-9])?$`)

// ValidName reports whether a network can have the name s. Its interface, its
// boot unit and its files on a host are named after it.
func ValidName(s string) bool { return name.MatchString(s) }

// Interface is the name of the interface that a host has for the network name.
func Interface(name string) string { return "wg-" + name }
