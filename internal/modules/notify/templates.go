package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// controllerName is how a template names a host-less change's host.
const controllerName = "the controller"

// maxHostName bounds a host's name in a template.
const maxHostName = 64

// factPattern is what an id, action name, state, version or error code
// in a template may be. Agents supply some facts, and bodies leave for
// third parties, so anything else is written as "unknown".
var factPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}$`) })

func fact(s string) string {
	if !factPattern().MatchString(s) {
		return "unknown"
	}
	return s
}

// oneLine is s with every control character replaced by a space.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// truncate is s cut to at most n runes.
func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// templateSeverity is each templated kind's severity when the caller names
// none.
var templateSeverity = map[string]string{
	core.NotifyChangeFailed:          core.SeverityWarning,
	core.NotifyChangeAutoReverted:    core.SeverityWarning,
	core.NotifyRolloutFailed:         core.SeverityCritical,
	core.NotifyUpdateRolledBack:      core.SeverityCritical,
	core.NotifyBackupFailed:          core.SeverityCritical,
	core.NotifyBackupOverdue:         core.SeverityWarning,
	core.NotifyStackDeployFailed:     core.SeverityCritical,
	core.NotifyImageUpdateAvailable:  core.SeverityInfo,
	core.NotifyImageAutoUpdateFailed: core.SeverityCritical,
	core.NotifyBaselineFindings:      core.SeverityWarning,
	core.NotifyRegistrySignInRefused: core.SeverityWarning,
}

// subjectPatterns is what each data service kind's subject may be: a
// backup plan slug, a stack name, an image reference, the Compose
// project, stack or database instance an automatic update targets, or a
// container registry. That of a security check counts its critical and high
// findings. Every other kind has no subject, except that of a change, which is
// left out where it is no plain name (changeSubject).
var subjectPatterns = sync.OnceValue(func() map[string]*regexp.Regexp {
	slug := regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	// A tag may hold uppercase letters, a repository's name none.
	image := regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]{0,254}(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@[a-z0-9]+:[0-9a-f]{1,64})?$`)
	return map[string]*regexp.Regexp{
		core.NotifyBackupFailed:          slug,
		core.NotifyBackupOverdue:         slug,
		core.NotifyStackDeployFailed:     slug,
		core.NotifyImageUpdateAvailable:  image,
		core.NotifyImageAutoUpdateFailed: regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,254}$`),
		core.NotifyBaselineFindings:      regexp.MustCompile(`^([1-9][0-9]{0,3} critical(, [1-9][0-9]{0,3} high)?|[1-9][0-9]{0,3} high)$`),
		core.NotifyRegistrySignInRefused: regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,253}(:[0-9]{1,5})?$`),
	}
})

// changeSubject is the name of what a change was about: a container, a project, a
// unit and the like. A path, an id of Docker's and free text are none.
var changeSubject = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.@-]{0,62}$`)

// render writes e's title and body from its kind's fixed template, its
// facts and its host's name, and its severity when e names none. A body
// carries only the host name, the action name, the change or rollout id,
// the state or version, the error code and the subject of a change, a data
// service or a security check: never an error's message or cause, the rest of
// an action's input or an output, since bodies leave for third parties. A subject outside its
// kind's pattern is refused rather than written as "unknown", since it is
// the event's point.
func render(ctx context.Context, tx *sql.Tx, e core.NotifyEvent) (core.NotifyEvent, error) {
	f := *e.Facts
	if p, ok := subjectPatterns()[e.Kind]; ok && !p.MatchString(f.Subject) {
		return e, fmt.Errorf("notify: a %s event's subject %q is refused", e.Kind, truncate(oneLine(f.Subject), 64))
	}
	// An automatic deploy whose plan was refused has no change.
	isAutomatic := e.Kind == core.NotifyStackDeployFailed || e.Kind == core.NotifyImageAutoUpdateFailed
	for _, v := range []*string{&f.ChangeID, &f.Action, &f.State, &f.RolloutID, &f.Version} {
		if *v != "" || !isAutomatic {
			*v = fact(*v)
		}
	}
	if f.ErrorCode != "" {
		f.ErrorCode = fact(f.ErrorCode)
	}
	host, err := hostName(ctx, tx, e.HostID)
	if err != nil {
		return e, err
	}
	host = truncate(oneLine(host), maxHostName)
	action := f.Action
	if changeSubject.MatchString(f.Subject) {
		action += " of " + f.Subject
	}
	withCode := func(s, code string) string {
		if code == "" {
			return s + "."
		}
		return s + " with error " + code + "."
	}
	switch e.Kind {
	case core.NotifyChangeFailed:
		e.Title = "Change failed on " + host
		change := fmt.Sprintf("Change %s (%s) on %s", f.ChangeID, action, host)
		switch f.State {
		case core.StateFailed:
			// An agent's journal tells of the failure before it is known whether the
			// change was put back.
			e.Body = withCode(change+" failed", f.ErrorCode) + " Its page says whether it was undone."
		case core.StateReverted:
			e.Body = withCode(change+" failed", f.ErrorCode) + " Nothing that it did is left."
		default:
			e.Body = withCode(change+" ended "+f.State, f.ErrorCode)
		}
	case core.NotifyChangeAutoReverted:
		e.Title = "Change reverted automatically on " + host
		e.Body = fmt.Sprintf("Change %s (%s) on %s was reverted automatically and ended %s.", f.ChangeID, action, host, f.State)
	case core.NotifyRolloutFailed:
		e.Title = "Update rollout failed on " + host
		e.Body = withCode(fmt.Sprintf("Rollout %s of version %s failed on %s", f.RolloutID, f.Version, host), f.ErrorCode)
	case core.NotifyUpdateRolledBack:
		e.Title = "Update rolled back on " + host
		e.Body = fmt.Sprintf("The update of %s to version %s in rollout %s was rolled back.", host, f.Version, f.RolloutID)
	case core.NotifyBackupFailed:
		e.Title = "Backup failed on " + host
		e.Body = fmt.Sprintf("A run of backup plan %s on %s failed or saved only some of its sources.", f.Subject, host)
	case core.NotifyBackupOverdue:
		e.Title = "Backup overdue on " + host
		e.Body = fmt.Sprintf("Backup plan %s on %s has no successful run since it was due.", f.Subject, host)
	case core.NotifyStackDeployFailed:
		e.Title = "Automatic deploy failed on " + host
		e.Body = fmt.Sprintf("An automatic deploy failed for stack %s on %s.", f.Subject, host) + automatic(f)
	case core.NotifyImageUpdateAvailable:
		e.Title = "Image update available on " + host
		e.Body = fmt.Sprintf("A newer image is available for %s on %s.", f.Subject, host)
	case core.NotifyImageAutoUpdateFailed:
		e.Title = "Automatic update failed on " + host
		e.Body = fmt.Sprintf("An automatic update failed for %s on %s.", f.Subject, host) + automatic(f)
	case core.NotifyBaselineFindings:
		if e.Title, e.Body, err = findingsText(f.State, host, f.Subject); err != nil {
			return e, err
		}
	case core.NotifyRegistrySignInRefused:
		e.Title = "Registry sign-in refused on " + host
		e.Body = fmt.Sprintf("%s refuses the sign-in stored on %s. Images that need it are not checked or updated while it is refused. "+
			"Replace it if the token has expired.", f.Subject, host)
	default:
		return e, fmt.Errorf("notify: the %s kind has no template", e.Kind)
	}
	if !f.LastUntil.IsZero() {
		e.Body += fmt.Sprintf(" No further message of this kind is sent about a change on %s until %s; the change history lists them all.",
			host, f.LastUntil.UTC().Format("2006-01-02 15:04 MST"))
	}
	if e.Severity == "" {
		e.Severity = templateSeverity[e.Kind]
	}
	return e, nil
}

// automatic is why the automatic deploy or update of f failed, what runs now and
// which change it was, as far as f says.
func automatic(f core.NotifyFacts) string {
	var s string
	switch code := errcode.Code(f.ErrorCode); {
	case f.ErrorCode == "" || code == errcode.NeedsRepair:
	case code == errcode.Unavailable && f.ChangeID != "":
		s = " Most often that is because its containers did not run healthy in time."
	case code.Known():
		s = " The reason: " + code.Title() + " (" + f.ErrorCode + ")."
	default:
		s = " The error is " + f.ErrorCode + "."
	}
	switch f.State {
	case core.StateReverted:
		s += " It was put back to what was there before."
	case core.StateNeedsRepair:
		s += " It could not be put back, and its change needs repair."
	}
	if f.ChangeID != "" {
		s += " The page of change " + f.ChangeID + " says more."
	}
	return s
}

// findingsText is the title and body of the event of a security check of
// host. state says what its findings were before, counts how many there are.
func findingsText(state, host, counts string) (title, body string, err error) {
	const todo = " The host's Security tab says what to do."
	switch state {
	case core.FindingsFirst:
		return "Security check of " + host + ": " + counts,
			"The first security check of " + host + " found " + counts + "." + todo, nil
	case core.FindingsNew:
		were := "were"
		if counts == "1 critical" || counts == "1 high" {
			were = "was"
		}
		return "New security findings on " + host + ": " + counts,
			"The security check of " + host + " found " + counts + " that " + were + " not there, or less severe, before." + todo, nil
	case core.FindingsReopened:
		return "Accepted findings on " + host + " are open again: " + counts,
			"The acceptance of " + counts + " on " + host + " ended. The host's Security tab says why.", nil
	case core.FindingsMixed:
		return "Security findings on " + host + ": " + counts,
			"The security check of " + host + " found " + counts + " that are new or no longer accepted." + todo, nil
	}
	return "", "", fmt.Errorf("notify: a %s event's state %q is refused", core.NotifyBaselineFindings, state)
}

// hostName is the name of host id, "the controller" for "", or the id when
// no host has it.
func hostName(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	if id == "" {
		return controllerName, nil
	}
	var name string
	err := tx.QueryRowContext(ctx, `SELECT name FROM core_hosts WHERE id = ?`, id).Scan(&name)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return id, nil
	case err != nil:
		return "", fmt.Errorf("notify: read the name of host %s: %w", id, err)
	}
	return name, nil
}
