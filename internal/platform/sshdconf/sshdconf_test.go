package sshdconf

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform"
)

// printed is part of what sshd -T prints on Ubuntu 24.04, with two ports
// and two lists added.
const printed = `port 22
port 2222
listenaddress [::]:22
permitrootlogin without-password
passwordauthentication yes
banner none
hostkey /etc/ssh/ssh_host_rsa_key
hostkey /etc/ssh/ssh_host_ed25519_key
authorizedkeysfile .ssh/authorized_keys .ssh/authorized_keys2
subsystem sftp /usr/lib/openssh/sftp-server 
allowusers deploy@10.8.0.0/24
allowusers anna
`

func TestParse(t *testing.T) {
	s := Parse([]byte(printed))
	for keyword, want := range map[string][]string{
		"port":               {"22", "2222"},
		"listenaddress":      {"[::]:22"},
		"permitrootlogin":    {"without-password"},
		"hostkey":            {"/etc/ssh/ssh_host_rsa_key", "/etc/ssh/ssh_host_ed25519_key"},
		"authorizedkeysfile": {".ssh/authorized_keys .ssh/authorized_keys2"},
		"subsystem":          {"sftp /usr/lib/openssh/sftp-server"},
		"allowusers":         {"deploy@10.8.0.0/24", "anna"},
	} {
		if !slices.Equal(s[keyword], want) {
			t.Errorf("%s is %q, want %q", keyword, s[keyword], want)
		}
	}
	if s.First("port") != "22" || s.First("usepam") != "" || len(s) != 9 {
		t.Errorf("first port %q, usepam %q, %d keywords", s.First("port"), s.First("usepam"), len(s))
	}
	if s := Parse([]byte("Port 22\r\n\n   \nusepam\n")); len(s) != 2 || s.First("port") != "22" || !slices.Equal(s["usepam"], []string{""}) {
		t.Errorf("a keyword in capitals, a blank line and one without a value: %q", s)
	}
}

// sshd answers each vector the exec rules allow, and notes what ran.
type sshd struct {
	t       *testing.T
	answers map[string]core.CmdResult
	errs    map[string]error
	ran     []string
}

func (s *sshd) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	k := strings.Join(cmd.Args, " ")
	if !slices.ContainsFunc(platform.ProductionRules(), func(r platform.ExecRule) bool { return r.Path == cmd.Path && r.Match(cmd.Args) == nil }) {
		s.t.Errorf("%s %s is not in the exec allowlist", cmd.Path, k)
	}
	s.ran = append(s.ran, k)
	return s.answers[k], s.errs[k]
}

func (*sshd) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("not faked")
}

func (*sshd) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("not faked")
}

func TestReadFallsBack(t *testing.T) {
	ctx := context.Background()
	noDir := core.CmdResult{ExitCode: 255, Stderr: []byte("Missing privilege separation directory: /run/sshd\r\n")}
	unknown := core.CmdResult{ExitCode: 1, Stderr: []byte("unknown option -- G\nusage: sshd [-46DdeiqTt]\n")}
	badFile := core.CmdResult{ExitCode: 255, Stderr: []byte("x.conf: line 1: Bad configuration option: Foo\r\nx.conf: terminating, 1 bad configuration options\r\n")}
	good := core.CmdResult{Stdout: []byte(printed)}
	conn := &platform.SshdConn{User: "deploy", Client: Internet, Local: netip.MustParseAddr("10.0.0.5"), Port: 22}
	const forConn = " -C user=deploy,host=203.0.113.1,addr=203.0.113.1,laddr=10.0.0.5,lport=22"
	for _, tt := range []struct {
		name    string
		conn    *platform.SshdConn
		answers map[string]core.CmdResult
		errs    map[string]error
		ran     []string
		err     string // "" is an answer
	}{
		{name: "sshd -T answers", answers: map[string]core.CmdResult{"-T": good}, ran: []string{"-T"}},
		{name: "sshd -T answers for a connection", conn: conn, answers: map[string]core.CmdResult{"-T" + forConn: good}, ran: []string{"-T" + forConn}},
		{name: "without /run/sshd", answers: map[string]core.CmdResult{"-T": noDir, "-G": good}, ran: []string{"-T", "-G"}},
		{name: "without /run/sshd for a connection", conn: conn,
			answers: map[string]core.CmdResult{"-T" + forConn: noDir, "-G -T" + forConn: good}, ran: []string{"-T" + forConn, "-G -T" + forConn}},
		{name: "sshd -T does not run", answers: map[string]core.CmdResult{"-G": good}, errs: map[string]error{"-T": context.DeadlineExceeded},
			ran: []string{"-T", "-G"}},
		{name: "a fault in the files", answers: map[string]core.CmdResult{"-T": badFile, "-G": badFile}, ran: []string{"-T", "-G"},
			err: "sshd -T exited 255: x.conf: line 1: Bad configuration option: Foo; x.conf: terminating, 1 bad configuration options"},
		{name: "an sshd without -G", answers: map[string]core.CmdResult{"-T": noDir, "-G": unknown}, ran: []string{"-T", "-G"},
			err: "sshd -T exited 255: Missing privilege separation directory: /run/sshd"},
		{name: "no sshd", errs: map[string]error{"-T": errors.New("no such file"), "-G": errors.New("the second")}, ran: []string{"-T", "-G"},
			err: "run sshd -T: no such file"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			x := &sshd{t: t, answers: tt.answers, errs: tt.errs}
			s, out, err := Read(ctx, x, tt.conn)
			if !slices.Equal(x.ran, tt.ran) {
				t.Errorf("ran sshd with %q, want %q", x.ran, tt.ran)
			}
			if tt.err != "" {
				if err == nil || err.Error() != tt.err || s != nil || out != nil {
					t.Errorf("answered %q, %q, %v; want the error %q alone", s, out, err, tt.err)
				}
				return
			}
			if err != nil || string(out) != printed || !slices.Equal(s["port"], []string{"22", "2222"}) {
				t.Errorf("answered %q, %q, %v", s, out, err)
			}
		})
	}
}
