package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
)

// planWire is the part of the API's Plan (spec section 12) the CLI reads.
type planWire struct {
	PlanID       string          `json:"planId"`
	HostID       *string         `json:"hostId"`
	Action       string          `json:"action"`
	Version      int             `json:"version"`
	Diff         []core.DiffLine `json:"diff"`
	Guards       []core.Guard    `json:"guards"`
	Confirmation *string         `json:"confirmation"`
}

// changeWire is the API's Change. A change from the agent socket is
// converted to it, so --json prints the same object either way. The
// lifecycle fields of spec 1.3 are left out when unset, so a change without
// them prints as it did before they existed.
type changeWire struct {
	ID             string           `json:"id"`
	HostID         *string          `json:"hostId"`
	Action         string           `json:"action"`
	Object         *string          `json:"object,omitempty"`
	Version        int              `json:"version"`
	Class          core.Class       `json:"class"`
	State          string           `json:"state"`
	Actor          string           `json:"actor"`
	CreatedAt      time.Time        `json:"createdAt"`
	UpdatedAt      time.Time        `json:"updatedAt"`
	RevertDeadline *time.Time       `json:"revertDeadline"`
	Output         json.RawMessage  `json:"output"`
	Error          *changeErrorWire `json:"error"`
	CompensatedBy  *string          `json:"compensatedBy"`
	ParentChangeID *string          `json:"parentChangeId,omitempty"`
	Owner          *string          `json:"owner,omitempty"`
	RepairedBy     *string          `json:"repairedBy,omitempty"`
	RepairOutcome  *string          `json:"repairOutcome,omitempty"`
	Override       json.RawMessage  `json:"override,omitempty"`
}

type changeErrorWire struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Cause   string `json:"cause,omitempty"`
}

// changePoll is how often the CLI reads a change it waits for (spec 1.6:
// every second), and changeSilence how long it goes on when nobody answers, as
// while the host or the controller starts again. They are variables so tests
// can shorten them.
var (
	changePoll    = time.Second
	changeSilence = 10 * time.Minute
)

// changeReader reads change id and returns it with its JSON.
type changeReader func(ctx context.Context, id string) (changeWire, json.RawMessage, error)

// waitChange reads change ch again every changePoll until nothing but a person
// moves it any more, and returns its last view and JSON. It says on standard
// error which change it waits for, that the change recovers, or that nobody
// answers. SIGINT and SIGTERM end the waiting and not the change.
func waitChange(cmd *cobra.Command, read changeReader, ch changeWire, raw json.RawMessage) (changeWire, json.RawMessage, error) {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	answered, said := time.Now(), ""
	ended := func() error {
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		return ExitWith(exitInterrupted, fmt.Errorf("no longer waiting; change %s goes on; see how it ends with: darkpanel change show %s", ch.ID, ch.ID))
	}
	say := func(format string, args ...any) {
		if s := sanitize(fmt.Sprintf(format, args...)); s != said {
			said = s
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), s)
		}
	}
	if ch.State == core.StateApplying || ch.State == core.StateUndoing {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Change %s: %s\n", sanitize(ch.ID), sanitize(ch.State))
	}
	for {
		switch ch.State {
		case core.StateApplying, core.StateUndoing:
		case core.StateRecovering:
			say("Change %s is recovering: waiting for it to end.", ch.ID)
		default:
			return ch, raw, nil
		}
		select {
		case <-ctx.Done():
			return changeWire{}, nil, ended()
		case <-time.After(changePoll):
		}
		next, nextRaw, err := read(ctx, ch.ID)
		var refusal *problemError
		switch {
		case err == nil:
			ch, raw, answered = next, nextRaw, time.Now()
		case ctx.Err() != nil:
			return changeWire{}, nil, ended()
		case errors.As(err, &refusal) && refusal.Status < http.StatusInternalServerError, time.Since(answered) >= changeSilence:
			return changeWire{}, nil, fmt.Errorf("change %s was %s and may still run: %w; see how it ended with: darkpanel change show %s",
				ch.ID, ch.State, err, ch.ID)
		default:
			say("%v. Change %s may still run: waiting up to %s for an answer.", err, ch.ID, core.InWords(changeSilence))
		}
	}
}

// addMutatingFlags adds --yes, --confirmation for an action whose plan names
// a phrase (irreversible, or TypedConfirmation), --confirm and
// --confirm-timeout for a revertible one, and --override for an action with
// Guards.
func addMutatingFlags(cmd *cobra.Command, spec core.ActionSpec) {
	cmd.Flags().Bool("yes", false, "apply without asking Apply? [y/N]; an action with a confirmation phrase still needs it")
	if spec.Class == core.ClassIrreversible || spec.TypedConfirmation {
		cmd.Flags().String("confirmation", "", "the confirmation phrase the plan names, instead of typing it")
	}
	switch spec.Class {
	case core.ClassRevertible:
		cmd.Flags().Bool("confirm", false, "confirm the change at once instead of leaving it pending until its revert deadline")
		addConfirmTimeoutFlag(cmd)
	}
	if len(spec.Guards) == 0 {
		return
	}
	var ids []string
	for _, g := range spec.Guards {
		if g.Overridable {
			ids = append(ids, g.ID)
		}
	}
	usage := "plan again with this failing guard overridden (repeatable)"
	if len(ids) > 0 {
		usage += "; overridable: " + strings.Join(ids, ", ")
	}
	cmd.Flags().StringArray("override", nil, usage)
}

// addConfirmTimeoutFlag adds --confirm-timeout, the revert timeout of the
// apply request (owner ruling R2).
func addConfirmTimeoutFlag(cmd *cobra.Command) {
	cmd.Flags().Int("confirm-timeout", 0, fmt.Sprintf(
		"seconds an unconfirmed change waits before it is reverted, %d to %d; 0 keeps the server's default of %d",
		int(lifecycle.MinConfirmTimeout/time.Second), int(lifecycle.MaxConfirmTimeout/time.Second),
		int(lifecycle.DefaultConfirmTimeout/time.Second)))
}

// confirmTimeout is the --confirm-timeout of cmd: 0 when the command has no
// such flag or it is 0, which leaves the server's default, else the
// duration, refused with a usage error outside the range the engine
// accepts.
func confirmTimeout(cmd *cobra.Command) (time.Duration, error) {
	if cmd.Flags().Lookup("confirm-timeout") == nil {
		return 0, nil
	}
	secs, err := cmd.Flags().GetInt("confirm-timeout")
	if err != nil {
		return 0, err
	}
	lo, hi := int(lifecycle.MinConfirmTimeout/time.Second), int(lifecycle.MaxConfirmTimeout/time.Second)
	if secs != 0 && (secs < lo || secs > hi) {
		return 0, usagef("--confirm-timeout must be %d to %d seconds, not %d", lo, hi, secs)
	}
	return time.Duration(secs) * time.Second, nil
}

// withOverrides sets the input's overrides to the --override ids when the
// flag was given.
func withOverrides(cmd *cobra.Command, input json.RawMessage) (json.RawMessage, error) {
	if !cmd.Flags().Changed("override") {
		return input, nil
	}
	ids, err := cmd.Flags().GetStringArray("override")
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(input, &obj); err != nil {
		return nil, fmt.Errorf("cli: read the input: %w", err)
	}
	if obj["overrides"], err = json.Marshal(ids); err != nil {
		return nil, err
	}
	return json.Marshal(obj)
}

// runMutating runs the mutating flow of one action (spec section 15), on
// the agent socket with --local. An invalid --confirm-timeout is refused
// before any request.
func (a *app) runMutating(cmd *cobra.Command, def core.ActionDef, fields []inputField, secrets []string) error {
	if _, err := confirmTimeout(cmd); err != nil {
		return err
	}
	local, err := a.useLocal(cmd)
	if err != nil {
		return err
	}
	var c *client
	if !local {
		if c, err = a.connect(cmd); err != nil {
			return err
		}
		if def.Spec.StepUp && c.token != "" {
			return needsStepUp(cmd)
		}
	}
	input, err := collectInput(cmd, fields, a.term, checkKnown(def))
	if err != nil {
		return err
	}
	if input, err = withOverrides(cmd, input); err != nil {
		return err
	}
	if local {
		return a.localMutating(cmd, def, input, secrets)
	}
	host, err := hostFor(cmd, c, def.Spec.Side)
	if err != nil {
		return err
	}
	if input, err = hostIDs(cmd.Context(), c, def.Spec.Side, input); err != nil {
		return err
	}
	return a.applyAndShow(cmd, apiCalls(c, def, host), input, secrets)
}

// needsStepUp refuses what the API refuses every token, before a secret is asked
// for that it could not use.
func needsStepUp(cmd *cobra.Command) error {
	return ExitWith(ExitAuth, fmt.Errorf("%s %s (%s)", cmd.CommandPath(), stepUpAdvice(cmd), errcode.StepUpUnavailable))
}

func stepUpAdvice(cmd *cobra.Command) string {
	advice := "needs an authenticator code, which an API token cannot give; use the web UI"
	if cmd.Annotations[annotationLocal] != "" {
		advice += ", or run it as root on the host itself with --local"
	}
	return advice
}

// applyAndShow runs the mutating flow over calls and shows the change: with
// --json its raw JSON on standard output, else its state and output for
// people.
func (a *app) applyAndShow(cmd *cobra.Command, calls actionCalls, input any, secrets []string) error {
	ch, raw, err := a.planAndApply(cmd, calls, input, false)
	if err != nil {
		return err
	}
	var takeErr error
	if calls.take != nil && len(secrets) > 0 && ch.State == core.StateCompleted {
		var taken bool
		if ch, raw, taken, takeErr = takeSecrets(cmd, calls, ch, raw); !taken {
			// What is shown is redacted, so there is nothing to store.
			secrets = nil
		}
	}
	out := cmd.OutOrStdout()
	overSocket := cmd.Flags().Lookup("socket") != nil
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		if _, err := fmt.Fprintf(out, "%s\n", raw); err != nil {
			return notShown(ch, err)
		}
	} else if overSocket && ch.State == core.StateFailed {
		return actionOutcome(ch)
	} else if err := printChange(out, ch, secrets); err != nil {
		return notShown(ch, err)
	}
	if takeErr != nil {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Take the secret outputs within 24 hours with POST %s using the same token.\n",
			changePath(ch.ID, "output"))
		return takeErr
	}
	if overSocket {
		return actionOutcome(ch)
	}
	return changeOutcome(ch, appliedStates...)
}

// notShown is err, that of writing ch to standard output, with what became of
// ch: a script that sees only the failure would run the command again.
func notShown(ch changeWire, err error) error {
	return fmt.Errorf("change %s is %s, but the answer could not be written: %w", ch.ID, ch.State, err)
}

// takeSecrets puts the unredacted output of completed change ch, taken
// through calls.take, into ch and into its JSON raw. An output that was
// already taken, or dropped after its 24 hours, leaves both as they are
// and says so on standard error; any other failure is returned, to be
// reported after the change is shown.
func takeSecrets(cmd *cobra.Command, calls actionCalls, ch changeWire, raw json.RawMessage) (changeWire, json.RawMessage, bool, error) {
	value, err := calls.take(cmd.Context(), ch.ID)
	var problem *problemError
	switch {
	case err == nil:
	case errors.As(err, &problem) && problem.Code == errcode.ChangeNotFound:
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(),
			"The secret outputs of change %s were already taken or are older than 24 hours; they cannot be shown again.\n", sanitize(ch.ID))
		return ch, raw, false, nil
	default:
		return ch, raw, false, err
	}
	ms, err := members(raw)
	if err != nil {
		return ch, raw, false, fmt.Errorf("decode the change: %w", err)
	}
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range ms {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(m.Key)
		b.Write(key)
		b.WriteByte(':')
		if m.Key == "output" {
			b.Write(value)
		} else {
			b.Write(m.Value)
		}
	}
	b.WriteByte('}')
	ch.Output = value
	return ch, b.Bytes(), true, nil
}

// actionCalls are the plan and apply of one action, on the controller API
// or on the agent socket. apply returns the change, which may still be
// applying and which change reads again, and its JSON; a zero confirmTimeout
// leaves the server's default.
type actionCalls struct {
	// undoable is true for a compensable action, or a composite with
	// CompositeUndo, that still asks for its confirmation phrase
	// (TypedConfirmation): the prompt then does not say the change cannot be
	// undone.
	undoable bool
	plan     func(ctx context.Context, input any) (planWire, error)
	apply    func(ctx context.Context, planID, confirmation string, confirmNow bool, confirmTimeout time.Duration) (changeWire, json.RawMessage, error)
	change   changeReader
	// take returns a completed change's unredacted output, once. It is set
	// for an action whose apply answers before its handler ran (LongRunning
	// or a composite), whose recorded output is redacted; nil otherwise, and
	// on the agent socket, which has no such route.
	take func(ctx context.Context, changeID string) (json.RawMessage, error)
}

// apiCalls are def's plan and apply on the API c reaches, under host for an
// agent-side action.
func apiCalls(c *client, def core.ActionDef, host string) actionCalls {
	var take func(ctx context.Context, changeID string) (json.RawMessage, error)
	if def.Spec.LongRunning || def.Spec.Class == core.ClassComposite {
		take = func(ctx context.Context, changeID string) (json.RawMessage, error) {
			var out struct {
				Value json.RawMessage `json:"value"`
			}
			err := c.do(ctx, http.MethodPost, changePath(changeID, "output"), nil, &out)
			return out.Value, err
		}
	}
	return actionCalls{
		take:     take,
		change:   c.readChange,
		undoable: def.Spec.Class == core.ClassCompensable || def.Spec.CompositeUndo,
		plan: func(ctx context.Context, input any) (planWire, error) {
			var plan planWire
			err := c.waiting(def.Spec).do(ctx, http.MethodPost, actionPath(def, host, "plan"), map[string]any{"input": input}, &plan)
			return plan, err
		},
		apply: func(ctx context.Context, planID, confirmation string, confirmNow bool, confirmTimeout time.Duration) (changeWire, json.RawMessage, error) {
			body := map[string]any{"planId": planID}
			if confirmation != "" {
				body["confirmation"] = confirmation
			}
			if confirmNow {
				body["confirmNow"] = true
			}
			if confirmTimeout != 0 {
				body["confirmTimeoutSeconds"] = int(confirmTimeout / time.Second)
			}
			var raw json.RawMessage
			// It plans again before it starts the change.
			if err := c.waiting(def.Spec).do(ctx, http.MethodPost, actionPath(def, host, "apply"), body, &raw); err != nil {
				return changeWire{}, nil, err
			}
			ch, err := decodeChange(raw)
			return ch, raw, err
		},
	}
}

// planAndApply plans with input, shows the plan, asks, applies, and waits for
// the end of the change. An invalid --confirm-timeout refuses before the plan;
// a failing guard, a declined question or a wrong phrase refuses before
// anything is applied. The plan goes to standard output, or to standard error
// with --json. agreed skips the Apply? [y/N] question, as --yes does, for a
// step of a flow the operator already agreed to; it never skips the
// confirmation phrase.
func (a *app) planAndApply(cmd *cobra.Command, calls actionCalls, input any, agreed bool) (changeWire, json.RawMessage, error) {
	ctx := cmd.Context()
	info := cmd.OutOrStdout()
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		info = cmd.ErrOrStderr()
	}
	timeout, err := confirmTimeout(cmd)
	if err != nil {
		return changeWire{}, nil, err
	}
	plan, err := calls.plan(ctx, input)
	if err != nil {
		return changeWire{}, nil, err
	}
	printPlan(info, plan)
	for _, g := range plan.Guards {
		if !g.OK {
			if g.Overridable {
				_, _ = fmt.Fprintf(info, "override it with --override %s\n", sanitize(g.ID))
			}
			return changeWire{}, nil, refusedf("guard %s failed: %s; nothing was applied", g.ID, g.Message)
		}
	}
	if err := a.askApply(cmd, agreed); err != nil {
		return changeWire{}, nil, err
	}
	var phrase string
	if plan.Confirmation != nil && *plan.Confirmation != "" {
		if phrase, err = a.confirmation(cmd, *plan.Confirmation, calls.undoable); err != nil {
			return changeWire{}, nil, err
		}
	}
	now, _ := cmd.Flags().GetBool("confirm")
	ch, raw, err := calls.apply(ctx, plan.PlanID, phrase, now, timeout)
	var refusal *problemError
	switch {
	case err == nil:
		return waitChange(cmd, calls.change, ch, raw)
	case ctx.Err() != nil, errors.As(err, &refusal) && refusal.Code.Answered():
		return changeWire{}, nil, err
	}
	// Whoever was asked may still finish an apply whose answer is lost, so
	// running the command again could apply the change twice.
	host := ""
	if plan.HostID != nil {
		host = " --host " + *plan.HostID
	}
	return changeWire{}, nil, fmt.Errorf("%w; whether plan %s was applied is unknown: see darkpanel change list%s before you apply it again",
		err, plan.PlanID, host)
}

// askApply asks Apply? [y/N] unless --yes or agreed; without a terminal it
// refuses, because only --yes can answer.
func (a *app) askApply(cmd *cobra.Command, agreed bool) error {
	if yes, _ := cmd.Flags().GetBool("yes"); yes || agreed {
		return nil
	}
	if !a.term.isTerm {
		return refusedf("standard input is not a terminal; pass --yes to apply")
	}
	answer, err := a.term.line("Apply? [y/N] ")
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if ans := strings.ToLower(strings.TrimSpace(answer)); ans != "y" && ans != "yes" {
		return refusedf("not applied")
	}
	return nil
}

// confirmation returns the phrase a plan needs: from --confirmation, else
// typed on the terminal. A phrase that differs is refused here, before the
// apply. undoable leaves out "cannot be undone" for a compensable action.
func (a *app) confirmation(cmd *cobra.Command, want string, undoable bool) (string, error) {
	given, _ := cmd.Flags().GetString("confirmation")
	if given == "" {
		if !a.term.isTerm {
			if undoable {
				return "", refusedf("this change needs its confirmation phrase: pass --confirmation %s, or run on a terminal", shellWord(want))
			}
			return "", refusedf("this change cannot be undone: pass --confirmation %s, or run on a terminal", shellWord(want))
		}
		prompt := "This cannot be undone. Type %s to confirm: "
		if undoable {
			prompt = "Type %s to confirm: "
		}
		var err error
		given, err = a.term.line(fmt.Sprintf(prompt, sanitize(want)))
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
	}
	if given != want {
		return "", refusedf("the confirmation does not match %q; nothing was applied", want)
	}
	return given, nil
}

// shellWord is s as one word of a command line to copy: in single quotes when
// a shell would take it for anything else.
func shellWord(s string) string {
	special := func(r rune) bool {
		plain := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:@%+,=", r)
		return !plain
	}
	if s != "" && !strings.ContainsFunc(s, special) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// printPlan writes the plan's diff and guards, sanitized.
func printPlan(w io.Writer, p planWire) {
	target := fmt.Sprintf("%s/v%d", p.Action, p.Version)
	if p.HostID != nil {
		target += " on host " + *p.HostID
	}
	_, _ = fmt.Fprintf(w, "Plan for %s:\n", sanitize(target))
	if len(p.Diff) == 0 {
		_, _ = fmt.Fprintln(w, "  (no changes)")
	}
	for _, d := range p.Diff {
		_, _ = fmt.Fprintf(w, "  %s %s\n", sanitize(d.Op), sanitize(d.Text))
	}
	if len(p.Guards) == 0 {
		return
	}
	_, _ = fmt.Fprintln(w, "Guards:")
	for _, g := range p.Guards {
		status := "ok    "
		if !g.OK {
			status = "FAILED"
		}
		_, _ = fmt.Fprintf(w, "  %s  %s: %s\n", status, sanitize(g.ID), sanitize(g.Message))
	}
}

// printChange writes a change's state, how to confirm one that waits for it,
// who owns it, how it was repaired, how to repair one that needs it, and its
// output with the note on secret outputs.
func printChange(w io.Writer, ch changeWire, secrets []string) error {
	if _, err := fmt.Fprintf(w, "Change %s: %s\n", sanitize(ch.ID), sanitize(ch.State)); err != nil {
		return err
	}
	if ch.State == core.StatePending && ch.RevertDeadline != nil {
		if _, err := fmt.Fprintf(w, "Confirm it before %s with: darkpanel change confirm %s\nUnless confirmed by then, it is reverted.\n",
			ch.RevertDeadline.UTC().Format(time.RFC3339), sanitize(ch.ID)); err != nil {
			return err
		}
	}
	if ch.State == core.StateAwaitingConfirmation {
		if _, err := fmt.Fprintf(w, "Confirm it with: darkpanel change confirm %s\nUnless confirmed in time, it is undone.\n", sanitize(ch.ID)); err != nil {
			return err
		}
	}
	if ch.Owner != nil {
		if _, err := fmt.Fprintf(w, "Owner: %s\n", sanitize(*ch.Owner)); err != nil {
			return err
		}
	}
	if ch.RepairedBy != nil {
		outcome := ""
		if ch.RepairOutcome != nil {
			outcome = " (" + *ch.RepairOutcome + ")"
		}
		if _, err := fmt.Fprintf(w, "Repaired by change %s%s\n", sanitize(*ch.RepairedBy), sanitize(outcome)); err != nil {
			return err
		}
	}
	if ch.State == core.StateNeedsRepair {
		if ch.Error != nil {
			cause := ""
			if ch.Error.Cause != "" {
				cause = ", caused by " + ch.Error.Cause
			}
			if _, err := fmt.Fprintf(w, "Needs repair: %s (%s%s)\n",
				sanitizeLines(ch.Error.Message), sanitize(ch.Error.Code), sanitize(cause)); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, "Repair it with: darkpanel change repair %s\nOr give it up with: darkpanel change release %s --reason <why>\n",
			sanitize(ch.ID), sanitize(ch.ID)); err != nil {
			return err
		}
	}
	if len(ch.Output) == 0 || string(ch.Output) == "null" {
		return nil
	}
	if err := render(w, ch.Output); err != nil {
		return err
	}
	noteSecrets(w, secrets, ch.Output)
	return nil
}

// appliedStates are the states of a change that was applied; a person still
// has to confirm the last two.
var appliedStates = []string{core.StateCompleted, core.StateConfirmed, core.StatePending, core.StateAwaitingConfirmation}

// changeOutcome is the error of a change that did not end in one of good. The
// API answers such a change with status 200 (spec section 12), so the CLI
// decides the exit code from the state, and a state it does not know is an
// error.
func changeOutcome(ch changeWire, good ...string) error {
	return outcomeOf("change "+ch.ID, ch, good...)
}

func outcomeOf(what string, ch changeWire, good ...string) error {
	if slices.Contains(good, ch.State) {
		return nil
	}
	if ch.Error != nil {
		return fmt.Errorf("%s %s: %s (%s)", what, ch.State, ch.Error.Message, ch.Error.Code)
	}
	return fmt.Errorf("%s %s", what, ch.State)
}
