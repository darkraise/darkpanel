package cli

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/controller/auth"
)

// testTOTPSecret is a 20-byte TOTP secret in unpadded base32.
const testTOTPSecret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP" //nolint:gosec // G101: a test TOTP secret, not a credential

const testUserPassword = "correct horse battery" //nolint:gosec // G101: a test password, not a credential

func enrollmentChange(id, action string) string {
	return changeJSON(id, action, "compensable", "completed", fmt.Sprintf(`"revertDeadline":null,`+
		`"output":{"user":{"id":"u1","username":"ann","role":"admin","state":"pending","createdAt":"2026-10-18T12:00:00Z"},`+
		`"totpSecret":%q},"error":null,"compensatedBy":"core.user.delete"`, testTOTPSecret))
}

// activation is the plan and apply of core.user.activate with code.
func activation(code, state string) []exchange {
	extra := `"revertDeadline":null,"output":{"id":"u1","username":"ann","role":"admin","state":"active","createdAt":"2026-10-18T12:00:00Z"},` +
		`"error":null,"compensatedBy":"core.user.reset-totp"`
	if state == "failed" {
		extra = `"revertDeadline":null,"output":null,"error":{"code":"request.invalid_input","message":"code: does not match the authenticator"},` +
			`"compensatedBy":"core.user.reset-totp"`
	}
	return []exchange{
		{method: "POST", path: "/api/v1/actions/core.user.activate/v1/plan", body: `{"input":{"username":"ann","code":"` + code + `"}}`,
			reply: planJSON("pa", "core.user.activate", "", "", `[{"id":"user-pending","ok":true,"message":"ann is pending"}]`)},
		{method: "POST", path: "/api/v1/actions/core.user.activate/v1/apply", body: `{"planId":"pa"}`,
			reply: changeJSON("ca", "core.user.activate", "compensable", state, extra)},
	}
}

func TestUserCreateEnrollment(t *testing.T) {
	code, err := auth.TOTPCode(testTOTPSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := append([]exchange{
		{method: "POST", path: "/api/v1/actions/core.user.create/v1/plan",
			body:  `{"input":{"username":"ann","password":"` + testUserPassword + `"}}`,
			reply: planJSON("pc", "core.user.create", "", "", `[{"id":"username-free","ok":true,"message":"ann is free"}]`)},
		{method: "POST", path: "/api/v1/actions/core.user.create/v1/apply", body: `{"planId":"pc"}`,
			reply: enrollmentChange("cc", "core.user.create")},
	}, activation(code, "completed")...)
	sock := newFakeSocket(t, want...)
	cli := cliEnv{terminal: true, stdin: "y\n", secrets: []string{testUserPassword, testUserPassword, code}}
	out, errOut, exit := cli.run(t, "user", "create", "--username", "ann", "--socket", sock)
	uri := "otpauth://totp/Darkpanel:ann?secret=" + testTOTPSecret + "&issuer=Darkpanel&algorithm=SHA1&digits=6&period=30"
	for _, s := range []string{"Change cc: completed\n", "URI: " + uri + "\n", "Secret: " + testTOTPSecret + "\n",
		"The secret will not be shown again", "▀", "Change ca: completed\n", "User ann is active"} {
		if !strings.Contains(out, s) {
			t.Errorf("stdout lacks %q", s)
		}
	}
	if exit != 0 || errOut != "Password (12 to 128 characters): \nRepeat the password: \nApply? [y/N] Code from the authenticator app: \n" {
		t.Errorf("exit %d, err %q\nout %s", exit, errOut, out)
	}
	if strings.Contains(out+errOut, testUserPassword) {
		t.Error("the password was echoed")
	}
	if out, _, exit := cli.run(t, "user", "create", "--help"); exit != 0 || strings.Contains(out, "--json") || !strings.Contains(out, "--username") {
		t.Errorf("exit %d, the help names --json, which the command refuses:\n%s", exit, out)
	}
}

// TestEnrollmentAsksForTheCodeAgain: the first codes of a new owner are easily mistyped or too old.
func TestEnrollmentAsksForTheCodeAgain(t *testing.T) {
	code, err := auth.TOTPCode(testTOTPSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	created := []exchange{
		{method: "POST", path: "/api/v1/actions/core.user.create/v1/plan",
			body:  `{"input":{"username":"ann","password":"` + testUserPassword + `"}}`,
			reply: planJSON("pc", "core.user.create", "", "", `[]`)},
		{method: "POST", path: "/api/v1/actions/core.user.create/v1/apply", body: `{"planId":"pc"}`,
			reply: enrollmentChange("cc", "core.user.create")},
	}
	notDigits := exchange{method: "POST", path: "/api/v1/actions/core.user.activate/v1/plan", body: `{"input":{"username":"ann","code":"12"}}`,
		status: 422, problem: true, reply: `{"type":"about:blank","title":"Invalid input","status":422,"detail":"input does not match the action's schema",` +
			`"code":"request.invalid_input","errors":[{"path":"/code","message":"must be six digits"}]}`}
	sock := newFakeSocket(t, slices.Concat(created, activation("000000", "failed"), []exchange{notDigits}, activation(code, "completed"))...)
	args := []string{"user", "create", "--username", "ann", "--yes", "--socket", sock}
	out, errOut, exit := cliEnv{terminal: true, secrets: []string{testUserPassword, testUserPassword, "000000", "12", code}}.run(t, args...)
	for _, s := range []string{"code: does not match the authenticator\n", "\ncode: must be six digits\n"} {
		if !strings.Contains(errOut, s) {
			t.Errorf("err lacks %q: %q", s, errOut)
		}
	}
	if exit != 0 || !strings.Contains(out, "User ann is active") {
		t.Errorf("exit %d, out %q, err %q", exit, out, errOut)
	}

	wrong := activation("000000", "failed")
	sock = newFakeSocket(t, slices.Concat(created, wrong, wrong, wrong)...)
	args[len(args)-1] = sock
	_, errOut, exit = cliEnv{terminal: true, secrets: []string{testUserPassword, testUserPassword, "000000", "000000", "000000"}}.run(t, args...)
	if exit != ExitError || !strings.Contains(errOut, "darkpanel: core.user.activate failed: code: does not match the authenticator (request.invalid_input); activate the user with: darkpanel user activate --username ann") {
		t.Errorf("after the last attempt: exit %d, err %q", exit, errOut)
	}
}

// TestUserActivateAsksLikeTheEnrollment: the command that finishes a failed
// enrollment asks for the code in the same way, and for nothing else.
func TestUserActivateAsksLikeTheEnrollment(t *testing.T) {
	sock := newFakeSocket(t, slices.Concat(activation("000000", "failed"), activation("123456", "completed"))...)
	args := []string{"user", "activate", "--username", "ann", "--socket", sock}
	out, errOut, exit := cliEnv{terminal: true, secrets: []string{"000000", "123456"}}.run(t, args...)
	const ask = "Code from the authenticator app: \n"
	if want := ask + "code: does not match the authenticator\n" + ask; exit != ExitOK || errOut != want || !strings.Contains(out, "User ann is active and can log in.") {
		t.Errorf("exit %d, out %q, err %q; want err %q", exit, out, errOut, want)
	}

	sock = newFakeSocket(t, activation("123456", "completed")...)
	args[len(args)-1] = sock
	out, errOut, exit = cliEnv{stdin: "123456\n"}.run(t, append(args, "--yes")...)
	if exit != ExitOK || !strings.Contains(out, "state: active") {
		t.Errorf("a script: exit %d, out %q, err %q", exit, out, errOut)
	}
}

// TestAWrongUserNameComesBeforeThePassword: nothing is asked for, and nothing
// sent, for a name that is refused.
func TestAWrongUserNameComesBeforeThePassword(t *testing.T) {
	sock := newFakeSocket(t)
	const want = "/username: must have 1 to 64 characters, each a-z, 0-9, hyphen, dot or underscore, and start with a-z or 0-9\n"
	for _, command := range []string{"create", "reset-password", "reset-totp", "activate"} {
		_, errOut, exit := cliEnv{terminal: true}.run(t, "user", command, "--username", "Büro", "--socket", sock)
		if exit != ExitError || !strings.HasSuffix(errOut, want) || strings.Contains(errOut, "assword") || strings.Contains(errOut, "Code") {
			t.Errorf("user %s: exit %d, err %q", command, exit, errOut)
		}
	}
}

// TestResetPasswordAsksTwice: a typing error must not become the new password,
// since the user's sessions and tokens end with the change.
func TestResetPasswordAsksTwice(t *testing.T) {
	sock := newFakeSocket(t,
		exchange{method: "POST", path: "/api/v1/actions/core.user.reset-password/v1/plan",
			body:  `{"input":{"username":"ann","password":"` + testUserPassword + `"}}`,
			reply: planJSON("pr", "core.user.reset-password", "", "ann", `[]`)},
		exchange{method: "POST", path: "/api/v1/actions/core.user.reset-password/v1/apply", body: `{"planId":"pr","confirmation":"ann"}`,
			reply: changeJSON("cr", "core.user.reset-password", "irreversible", "completed", noExtra)})
	args := []string{"user", "reset-password", "--username", "ann", "--yes", "--confirmation", "ann", "--socket", sock}
	_, errOut, exit := cliEnv{terminal: true, secrets: []string{testUserPassword, testUserPassword}}.run(t, args...)
	if exit != 0 || errOut != "Password (12 to 128 characters): \nRepeat the password: \n" {
		t.Errorf("exit %d, err %q", exit, errOut)
	}

	args[len(args)-1] = newFakeSocket(t)
	for _, tt := range []struct {
		secrets []string
		want    string
	}{
		{[]string{testUserPassword, testUserPassword + "x"}, "darkpanel: the passwords do not match\n"},
		{[]string{"short"}, "darkpanel: the password must have 12 to 128 characters\n"},
	} {
		if _, errOut, exit = (cliEnv{terminal: true, secrets: tt.secrets}).run(t, args...); exit != ExitUsage || !strings.HasSuffix(errOut, tt.want) {
			t.Errorf("exit %d, err %q, want %q", exit, errOut, tt.want)
		}
	}
}

// TestTheControllerSocketNeedsRoot: who forgot sudo hears it before any secret
// is asked for.
func TestTheControllerSocketNeedsRoot(t *testing.T) {
	was := socketAccess
	t.Cleanup(func() { socketAccess = was })
	socketAccess = func(string, uint32) error { return unix.EACCES }
	sock := newFakeSocket(t)
	for _, args := range [][]string{{"create"}, {"reset-password"}, {"reset-totp"}, {"activate"}, {"list"}} {
		args = append([]string{"user"}, args...)
		want := "darkpanel: only root on the controller's host may run darkpanel " + strings.Join(args, " ") + "; run it with sudo\n"
		args = append(args, "--socket", sock)
		if args[1] != "list" {
			args = append(args, "--username", "ann")
		}
		if _, errOut, exit := (cliEnv{terminal: true}).run(t, args...); exit != ExitUsage || errOut != want {
			t.Errorf("%v: exit %d, err %q, want %q", args, exit, errOut, want)
		}
	}
}

// TestLocalNeedsRoot: the same for the agent's socket. "Does not answer" would
// say that the agent is down.
func TestLocalNeedsRoot(t *testing.T) {
	was := socketAccess
	t.Cleanup(func() { socketAccess = was })
	socketAccess = func(string, uint32) error { return unix.EACCES }
	const want = "darkpanel: only root on this host may use --local; run it with sudo\n"
	for _, args := range [][]string{{"demo", "item", "get", "--id", "i1"}, {"demo", "item", "remove", "--id", "i1", "--yes"}, {"demo", "rule", "get"}} {
		if _, errOut, exit := (cliEnv{agentSocket: filepath.Join(socketDir(t), "agent.sock")}).run(t, append(args, "--local")...); exit != ExitUsage || errOut != want {
			t.Errorf("%v: exit %d, err %q, want %q", args, exit, errOut, want)
		}
	}
}

func TestUserCreateWithoutTerminal(t *testing.T) {
	code, err := auth.TOTPCode(testTOTPSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sock := newFakeSocket(t, append([]exchange{
		{method: "POST", path: "/api/v1/actions/core.user.create/v1/plan",
			body:  `{"input":{"username":"ann","password":"` + testUserPassword + `"}}`,
			reply: planJSON("pc", "core.user.create", "", "", `[]`)},
		{method: "POST", path: "/api/v1/actions/core.user.create/v1/apply", body: `{"planId":"pc"}`,
			reply: enrollmentChange("cc", "core.user.create")},
	}, activation(code, "completed")...)...)
	out, errOut, exit := cliEnv{stdin: testUserPassword + "\n" + code + "\n"}.run(t, "user", "create", "--username", "ann", "--yes", "--socket", sock)
	if exit != 0 || !strings.Contains(out, "User ann is active") {
		t.Errorf("exit %d, out %q, err %q", exit, out, errOut)
	}
}

// TestUserCreateMember: the interactive create sends --role, so a member is
// never created as an admin.
func TestUserCreateMember(t *testing.T) {
	code, err := auth.TOTPCode(testTOTPSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sock := newFakeSocket(t, append([]exchange{
		{method: "POST", path: "/api/v1/actions/core.user.create/v1/plan",
			body:  `{"input":{"username":"ann","password":"` + testUserPassword + `","role":"member"}}`,
			reply: planJSON("pc", "core.user.create", "", "", `[]`)},
		{method: "POST", path: "/api/v1/actions/core.user.create/v1/apply", body: `{"planId":"pc"}`,
			reply: enrollmentChange("cc", "core.user.create")},
	}, activation(code, "completed")...)...)
	out, errOut, exit := cliEnv{stdin: testUserPassword + "\n" + code + "\n"}.run(t, "user", "create", "--username", "ann",
		"--role", "member", "--yes", "--socket", sock)
	if exit != 0 || !strings.Contains(out, "User ann is active") {
		t.Errorf("exit %d, out %q, err %q", exit, out, errOut)
	}
}

func TestUserCreateRefusals(t *testing.T) {
	sock := newFakeSocket(t)
	cases := []struct {
		name string
		cli  cliEnv
		args []string
		want string
	}{
		{"passwords differ", cliEnv{terminal: true, secrets: []string{testUserPassword, "other password!"}},
			[]string{"--username", "ann"}, "do not match"},
		{"password too short", cliEnv{terminal: true, secrets: []string{"kurz"}},
			[]string{"--username", "ann"}, "the password must have 12 to 128 characters"},
		{"no username", cliEnv{terminal: true}, nil, "--username"},
		{"no password", cliEnv{}, []string{"--username", "ann", "--yes"}, "no password"},
		{"--json", cliEnv{terminal: true}, []string{"--username", "ann", "--json"}, "--json"},
		{"--input", cliEnv{terminal: true}, []string{"--username", "ann", "--input", "-"}, "takes no --input"},
	}
	for _, c := range cases {
		_, errOut, exit := c.cli.run(t, append(append([]string{"user", "create"}, c.args...), "--socket", sock)...)
		if exit != ExitUsage || !strings.Contains(errOut, c.want) {
			t.Errorf("%s: exit %d, err %q", c.name, exit, errOut)
		}
	}
}

func TestResetTOTPEnrollment(t *testing.T) {
	code, err := auth.TOTPCode(testTOTPSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reset := []exchange{
		{method: "POST", path: "/api/v1/actions/core.user.reset-totp/v1/plan", body: `{"input":{"username":"ann"}}`,
			reply: planJSON("pr", "core.user.reset-totp", "", "ann", `[]`)},
		{method: "POST", path: "/api/v1/actions/core.user.reset-totp/v1/apply", body: `{"planId":"pr","confirmation":"ann"}`,
			reply: changeJSON("cr", "core.user.reset-totp", "irreversible", "completed", fmt.Sprintf(`"revertDeadline":null,`+
				`"output":{"user":{"id":"u1","username":"ann","role":"admin","state":"pending","createdAt":"2026-10-18T12:00:00Z"},`+
				`"totpSecret":%q},"error":null,"compensatedBy":null`, testTOTPSecret))},
	}
	sock := newFakeSocket(t, append(append(reset, activation(code, "completed")...), append(reset, activation("000000", "failed")...)...)...)
	args := []string{"user", "reset-totp", "--username", "ann", "--yes", "--confirmation", "ann", "--socket", sock}
	out, errOut, exit := cliEnv{stdin: code + "\n"}.run(t, args...)
	if exit != 0 || !strings.Contains(out, "Secret: "+testTOTPSecret) || !strings.Contains(out, "User ann is active") {
		t.Errorf("reset-totp: exit %d, out %q, err %q", exit, out, errOut)
	}
	_, errOut, exit = cliEnv{stdin: "000000\n"}.run(t, args...)
	if exit != ExitError || !strings.Contains(errOut, "darkpanel user activate --username ann --socket "+sock) {
		t.Errorf("wrong code: exit %d, err %q", exit, errOut)
	}
}

func TestResetTOTPRefusesNoncanonicalSecret(t *testing.T) {
	sock := newFakeSocket(t,
		exchange{method: "POST", path: "/api/v1/actions/core.user.reset-totp/v1/plan", body: `{"input":{"username":"ann"}}`,
			reply: planJSON("pr", "core.user.reset-totp", "", "ann", `[]`)},
		exchange{method: "POST", path: "/api/v1/actions/core.user.reset-totp/v1/apply", body: `{"planId":"pr","confirmation":"ann"}`,
			reply: changeJSON("cr", "core.user.reset-totp", "irreversible", "completed", fmt.Sprintf(`"revertDeadline":null,`+
				`"output":{"user":{"id":"u1","username":"ann","role":"admin","state":"pending","createdAt":"2026-10-18T12:00:00Z"},`+
				`"totpSecret":%q},"error":null,"compensatedBy":null`, "JBSWY3DP\rEHPK3PXPJBSWY3DPEHPK3PXP"))},
	)
	out, errOut, exit := cliEnv{stdin: "000000\n"}.run(t, "user", "reset-totp", "--username", "ann", "--yes", "--confirmation", "ann", "--socket", sock)
	if exit == ExitOK || !strings.Contains(errOut, "no valid TOTP secret") || strings.Contains(out, "\r") || strings.Contains(out, "Secret:") {
		t.Errorf("exit %d, out %q, err %q", exit, out, errOut)
	}
}

func TestActivateHintKeepsTheConnectionFlags(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{nil, "darkpanel user activate --username ann"},
		{[]string{"--dev"}, "darkpanel user activate --username ann --dev"},
		{[]string{"--socket", "/run/dp.sock"}, "darkpanel user activate --username ann --socket /run/dp.sock"},
		{[]string{"--dev", "--socket", "/run/dp.sock"}, "darkpanel user activate --username ann --dev --socket /run/dp.sock"},
		{[]string{"--dev=false"}, "darkpanel user activate --username ann"},
	}
	for _, c := range cases {
		cmd := &cobra.Command{Use: "create"}
		addConnFlags(cmd, true, false)
		if err := cmd.ParseFlags(c.args); err != nil {
			t.Fatal(err)
		}
		if got := activateHint(cmd, "ann"); got != c.want {
			t.Errorf("%v: hint %q, want %q", c.args, got, c.want)
		}
	}
}
