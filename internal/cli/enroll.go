package cli

import (
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/mdp/qrterminal/v3"
	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/controller/auth"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// The actions whose generated commands run the TOTP enrollment (spec
// section 15), and the one that ends it.
const (
	actionUserCreate    = "core.user.create"
	actionUserResetTOTP = "core.user.reset-totp"
	actionUserActivate  = "core.user.activate"
)

// latestAction returns the highest version of the action name in reg.
func latestAction(reg *core.Registry, name string) (core.ActionDef, bool) {
	var def core.ActionDef
	found := false
	for _, a := range reg.Actions() {
		if a.Spec.Name == name {
			def, found = a, true
		}
	}
	return def, found
}

// codeAttempts is how often a terminal asks for the code before the command
// ends; the user stays pending and can still be activated.
const codeAttempts = 3

// wrapEnrollment makes the generated `user create` and `user reset-totp`
// commands run the enrollment flow, and `user activate` on a terminal its end. They keep their flags and annotations,
// so FindCommand still reports them; --input and --json are hidden, because
// the flow asks for the password and the code itself and refuses both.
func (a *app) wrapEnrollment(root *cobra.Command) {
	activate, ok := latestAction(a.opts.Registry, actionUserActivate)
	if !ok {
		return
	}
	for _, name := range []string{actionUserCreate, actionUserResetTOTP} {
		cmd, found := FindCommand(root, name)
		def, ok := latestAction(a.opts.Registry, name)
		if !found || !ok {
			continue
		}
		cmd.RunE = func(cmd *cobra.Command, _ []string) error { return a.runEnrollment(cmd, def, activate) }
		_ = cmd.Flags().MarkHidden("input")
		_ = cmd.Flags().MarkHidden("json")
	}
	if cmd, found := FindCommand(root, actionUserActivate); found {
		generated := cmd.RunE
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			if fl := cmd.Flags(); !a.term.isTerm || fl.Changed("json") || fl.Changed("input") || !fl.Changed("username") {
				return generated(cmd, args)
			}
			return a.runActivate(cmd, activate)
		}
	}
}

// runEnrollment applies def (core.user.create, which first asks for the
// password twice, or core.user.reset-totp), shows the new TOTP secret as a
// QR code with its otpauth URI and the secret below it, asks for a code and
// applies core.user.activate with it. A terminal asks for another code when
// one is refused.
func (a *app) runEnrollment(cmd *cobra.Command, def, activate core.ActionDef) error {
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		return usagef("%s is interactive and has no --json output", cmd.CommandPath())
	}
	if in, _ := cmd.Flags().GetString("input"); in != "" {
		return usagef("%s asks for the password and the code itself and takes no --input", cmd.CommandPath())
	}
	username, _ := cmd.Flags().GetString("username")
	if username == "" {
		return usagef("required flag --username not set")
	}
	input := map[string]any{"username": username}
	known, err := json.Marshal(input)
	if err != nil {
		return err
	}
	if err := checkKnown(def)(known); err != nil {
		return err
	}
	c, err := a.connect(cmd)
	if err != nil {
		return err
	}
	if def.Spec.Name == actionUserCreate {
		password, err := a.newPassword(newPasswords[def.Spec.Name])
		if err != nil {
			return err
		}
		input["password"] = password
		if f := cmd.Flags().Lookup("role"); f != nil && f.Changed {
			input["role"] = f.Value.String()
		}
	}
	out := cmd.OutOrStdout()
	ch, _, err := a.planAndApply(cmd, apiCalls(c, def, ""), input, false)
	if err != nil {
		return err
	}
	if err := actionOutcome(ch); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Change %s: %s\n", sanitize(ch.ID), sanitize(ch.State))
	var en struct {
		TOTPSecret string `json:"totpSecret"`
	}
	if err := json.Unmarshal(ch.Output, &en); err != nil {
		return fmt.Errorf("decode the enrollment: %w", err)
	}
	// DecodeString skips CR and LF, so only a secret that re-encodes to
	// itself is free of characters a terminal would act on.
	b32 := base32.StdEncoding.WithPadding(base32.NoPadding)
	if raw, err := b32.DecodeString(en.TOTPSecret); err != nil || en.TOTPSecret == "" || b32.EncodeToString(raw) != en.TOTPSecret {
		return errors.New("the controller answered no valid TOTP secret")
	}
	uri := enrollmentURI(username, en.TOTPSecret)
	_, _ = fmt.Fprintln(out, "Scan this QR code with an authenticator app, or enter the secret by hand:")
	qrterminal.GenerateHalfBlock(uri, qrterminal.L, out)
	_, _ = fmt.Fprintf(out, "URI: %s\nSecret: %s\nThe secret will not be shown again.\n", sanitize(uri), sanitize(en.TOTPSecret))
	return a.askCode(cmd, c, activate, username, "; activate the user with: "+activateHint(cmd, username))
}

// runActivate is `user activate` for a person: it asks for the code as the
// enrollment does. A script keeps the generated command.
func (a *app) runActivate(cmd *cobra.Command, activate core.ActionDef) error {
	username, _ := cmd.Flags().GetString("username")
	known, err := json.Marshal(map[string]string{"username": username})
	if err != nil {
		return err
	}
	if err := checkKnown(activate)(known); err != nil {
		return err
	}
	c, err := a.connect(cmd)
	if err != nil {
		return err
	}
	return a.askCode(cmd, c, activate, username, "")
}

// askCode asks for a code and applies core.user.activate with it. A terminal
// asks for another one when a code is refused. next ends the error of the last.
func (a *app) askCode(cmd *cobra.Command, c *client, activate core.ActionDef, username, next string) error {
	for attempt := 1; ; attempt++ {
		code, err := a.term.secret("Code from the authenticator app: ")
		if errors.Is(err, io.EOF) {
			return usagef("no code given%s", next)
		}
		if err != nil {
			return err
		}
		refusal, err := a.activate(cmd, apiCalls(c, activate, ""), username, code)
		if err == nil {
			break
		}
		if refusal == "" || !a.term.isTerm || attempt == codeAttempts {
			return fmt.Errorf("%w%s", err, next)
		}
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), sanitizeLines(refusal))
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "User %s is active and can log in.\n", sanitize(username))
	return err
}

// activate applies core.user.activate with code. For an input that was refused,
// such as a wrong code, refusal says why.
func (a *app) activate(cmd *cobra.Command, calls actionCalls, username, code string) (refusal string, err error) {
	ch, _, err := a.planAndApply(cmd, calls, map[string]any{"username": username, "code": code}, true)
	var problem *problemError
	if errors.As(err, &problem) && problem.Code == errcode.InvalidInput {
		var fields []string
		for _, f := range problem.Fields {
			fields = append(fields, strings.TrimPrefix(f.Path, "/")+": "+f.Message)
		}
		if refusal = strings.Join(fields, "; "); refusal == "" {
			refusal = problem.Detail
		}
		return refusal, err
	}
	if err != nil {
		return "", err
	}
	if err = actionOutcome(ch); err != nil {
		if ch.Error != nil && ch.Error.Code == string(errcode.InvalidInput) {
			refusal = ch.Error.Message
		}
		return refusal, err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Change %s: %s\n", sanitize(ch.ID), sanitize(ch.State))
	return "", nil
}

// actionOutcome is changeOutcome for a command of the controller socket. It
// names the action instead of the change, which no command and no page shows.
func actionOutcome(ch changeWire) error {
	return outcomeOf(ch.Action, ch, appliedStates...)
}

// activateHint is the `user activate` command line that finishes the
// enrollment of username over the same socket as cmd.
func activateHint(cmd *cobra.Command, username string) string {
	hint := "darkpanel user activate --username " + shellWord(username)
	if dev, _ := cmd.Flags().GetBool("dev"); dev && cmd.Flags().Changed("dev") {
		hint += " --dev"
	}
	if cmd.Flags().Changed("socket") {
		path, _ := cmd.Flags().GetString("socket")
		hint += " --socket " + shellWord(path)
	}
	return hint
}

// passwordRule is how long a new password has to be.
type passwordRule struct {
	min, max int
	valid    func(password string) bool
}

var (
	panelPassword   = passwordRule{min: auth.MinPasswordLength, max: auth.MaxPasswordLength, valid: auth.ValidPasswordLength}
	accountPassword = passwordRule{min: 8, max: 256, valid: func(password string) bool {
		n := utf8.RuneCountInString(password)
		return n >= 8 && n <= 256
	}}
)

// newPasswords are the actions whose password is a new one, which a typing
// error would change unseen. Any other secret exists already, somewhere.
var newPasswords = map[string]passwordRule{
	actionUserCreate:           panelPassword,
	"core.user.reset-password": panelPassword,
	"users.user.create":        accountPassword,
	"users.password.set":       accountPassword,
}

// newPassword reads a new password: twice on a terminal, without echo, refusing
// two different answers; once from standard input otherwise.
func (a *app) newPassword(rule passwordRule) (string, error) {
	length := fmt.Sprintf("%d to %d characters", rule.min, rule.max)
	password, err := a.term.secret("Password (" + length + "): ")
	if errors.Is(err, io.EOF) {
		return "", usagef("no password: run on a terminal, or give it as one line on standard input")
	}
	if err != nil {
		return "", err
	}
	if !rule.valid(password) {
		return "", usagef("the password must have %s", length)
	}
	if !a.term.isTerm {
		return password, nil
	}
	again, err := a.term.secret("Repeat the password: ")
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if again != password {
		return "", usagef("the passwords do not match")
	}
	return password, nil
}

// enrollmentURI is the otpauth URI of spec section 8.
func enrollmentURI(username, secret string) string {
	return "otpauth://totp/Darkpanel:" + url.PathEscape(username) + "?secret=" + secret +
		"&issuer=Darkpanel&algorithm=SHA1&digits=6&period=30"
}
