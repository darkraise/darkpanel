// Package sshdconf reads the SSH daemon's settings as sshd itself takes them
// from its files.
package sshdconf

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

// Internet is the client address that stands for every address of the
// internet. It lies in a documentation range, so no host has it.
var Internet = netip.AddrFrom4([4]byte{203, 0, 113, 1})

// Settings are what sshd prints: each keyword in lower case with its values,
// one for each line.
type Settings map[string][]string

// First is the first value of keyword, "" when sshd printed none.
func (s Settings) First(keyword string) string {
	if v := s[keyword]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// Parse reads what sshd -T and sshd -G print.
func Parse(out []byte) Settings {
	s := Settings{}
	for line := range strings.Lines(string(out)) {
		keyword, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		if keyword == "" {
			continue
		}
		keyword = strings.ToLower(keyword)
		s[keyword] = append(s[keyword], strings.TrimSpace(value))
	}
	return s
}

// Read asks sshd for its settings: of its files alone, or for conn, with the
// Match blocks that fit it. It runs sshd -T, and when that fails sshd -G,
// which needs neither host keys nor /run/sshd: under socket activation that
// directory is missing from a start of the host until the first connection.
// When both fail it returns the first error. The bytes are what sshd printed.
func Read(ctx context.Context, x core.Runner, conn *platform.SshdConn) (Settings, []byte, error) {
	effective, parsed := platform.SshdEffective(), platform.SshdParsed()
	if conn != nil {
		effective, parsed = platform.SshdEffectiveFor(*conn), platform.SshdParsedFor(*conn)
	}
	out, err := run(ctx, x, effective)
	if err != nil {
		var perr error
		if out, perr = run(ctx, x, parsed); perr != nil {
			return nil, nil, err
		}
	}
	return Parse(out), out, nil
}

// NoRunDirectory is what sshd says without /run/sshd, which ssh.service makes
// when it starts and takes away when it stops.
const NoRunDirectory = "Missing privilege separation directory"

// Refusal is what a change or a read that needs sshd's settings answers for
// err, an error of Read. sshd's own words can quote its files, so they have a
// code that keeps them for admins.
func Refusal(err error) *errcode.Error {
	const unread = "sshd cannot read its settings: "
	if strings.Contains(err.Error(), NoRunDirectory) {
		return errcode.Wrap(errcode.ModuleUnavailable, err, unread+"/run/sshd is missing, as while SSH is stopped; start SSH and try again")
	}
	return errcode.Wrap(errcode.SshdRefused, err, unread+err.Error())
}

// run is what sshd prints for args; its error holds sshd's own words.
func run(ctx context.Context, x core.Runner, args []string) ([]byte, error) {
	res, err := x.Run(ctx, core.Cmd{Path: platform.SshdPath, Args: args})
	if err != nil {
		return nil, fmt.Errorf("run sshd %s: %w", args[0], err)
	}
	if res.ExitCode != 0 {
		// sshd ends each line of its messages with \r\n.
		words := strings.ReplaceAll(strings.TrimSpace(string(res.Stderr)), "\r\n", "; ")
		return nil, fmt.Errorf("sshd %s exited %d: %s", args[0], res.ExitCode, words)
	}
	return res.Stdout, nil
}
