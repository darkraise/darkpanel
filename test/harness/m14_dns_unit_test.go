//go:build harness

package harness

import (
	"errors"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func TestM14dUnitAddresses(t *testing.T) {
	want := []string{agentIPv4, agentIPv6}
	for _, c := range []struct {
		name string
		got  *[]string
		ok   bool
	}{
		{"the public interface", &[]string{agentIPv4, agentIPv6}, true},
		{"the private one too", &[]string{agentIPv4, agentPriv, agentIPv6}, false},
		{"Docker's bridge too", &[]string{agentIPv4, "203.0.113.1", agentIPv6}, false},
		{"IPv6 first", &[]string{agentIPv6, agentIPv4}, false},
		{"IPv4 alone", &[]string{agentIPv4}, false},
		{"none", &[]string{}, false},
		{"not read", nil, false},
	} {
		if err := m14dAddresses(c.got, want); (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok %v", c.name, err, c.ok)
		}
	}
}

func TestM14dUnitCommandRefused(t *testing.T) {
	const cmd = "vm c: darkpanel cloudflare zone list: Process exited with status "
	for _, c := range []struct {
		name string
		err  error
		ok   bool
	}{
		{"refused", errors.New(cmd + "1: darkpanel: no Cloudflare account is connected (cloud.not_connected)"), true},
		{"another refusal", errors.New(cmd + "4: darkpanel: this request needs a login (auth.required)"), false},
		{"not refused", nil, false},
		{"no such command", errors.New(cmd + `2: darkpanel: unknown command "zone" for "darkpanel cloudflare"`), false},
	} {
		if err := m14dCommandRefused(c.err, errcode.CloudNotConnected); (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok %v", c.name, err, c.ok)
		}
	}
}
