package update

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/docker/logfilter"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// What a failure keeps of the log of the container it is about.
const (
	keptLines   = 20
	keptLine    = 300 // characters of a line
	logReadTime = 10 * time.Second
)

// itsLog is the advice to read the log of a container that is still there.
var itsLog = lazyregexp.New(`; its log (?:says why: docker logs [\w.-]+|may say why)`)

// unready is the failure of a wait, or its pending state, that the container with
// this id is the cause of.
type unready struct {
	error
	id string
}

func (u unready) Unwrap() error { return u.error }

// keptLog is a failure with the end of the log of the container it is about.
type keptLog struct {
	error
	name string
	log  string // "" when it could not be read
}

func (k keptLog) Unwrap() error { return k.error }

// keepLog adds to err, the failure of an up or of the wait after it, the end of the
// log of the container that it is about: what puts the project back replaces the
// container, and its log is gone with it.
func keepLog(ctx context.Context, d Deps, p Project, err error) error {
	var u unready
	var w waitedFor
	if d.LogTail == nil || !errors.As(err, &u) && !errors.As(err, &w) {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), logReadTime)
	defer cancel()
	cs, lerr := containers(ctx, d.Docker, p.Name)
	if lerr != nil {
		return err
	}
	i := slices.IndexFunc(cs, func(c dockerapi.ContainerJSON) bool {
		return c.ID == u.id || w.container != "" && c.Name == "/"+w.container || w.service != "" && c.Config.Labels[serviceLabel] == w.service
	})
	if i < 0 {
		return err
	}
	k := keptLog{error: err, name: strings.TrimPrefix(cs[i].Name, "/")}
	if log, lerr := d.LogTail(ctx, cs[i].ID, keptLines); lerr == nil {
		k.log = endOf(masked(string(log), cs[i]))
	}
	if h := cs[i].State.Health; h != nil && len(h.Log) > 0 && h.Status != "healthy" {
		last := h.Log[len(h.Log)-1]
		k.log = strings.TrimPrefix(fmt.Sprintf("%s\nhealthcheck, exit status %d: %s", k.log, last.ExitCode, plain(masked(last.Output, cs[i]))), "\n")
	}
	return k
}

// minHidden is the length from which an environment value is masked. Shorter ones, such
// as a port or "true", are common words in a log.
const minHidden = 8

// masked is s without the values of c's environment, which holds the secrets of a stack
// and the password of a database, and which only reveal-env shows.
func masked(s string, c dockerapi.ContainerJSON) string {
	var values [][]byte
	for _, e := range c.Config.Env {
		if _, v, _ := strings.Cut(e, "="); len(v) >= minHidden {
			values = append(values, []byte(v))
		}
	}
	f := logfilter.New(values)
	return string(append(f.Push("", []byte(s)), f.Flush("")...))
}

// endOf is the last lines of log, each one that is not empty as plain text.
func endOf(log string) string {
	var lines []string
	for l := range strings.Lines(log) {
		if l = plain(l); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines[max(0, len(lines)-keptLines):], "\n")
}

var escapes = lazyregexp.New(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// plain is s as one line without the escape sequences of a terminal and without the
// value of a password option, cut to keptLine.
func plain(s string) string {
	s = strings.ToValidUTF8(escapes.ReplaceAllString(s, ""), "?")
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	s = dockerapi.Redact(s)
	if r := []rune(s); len(r) > keptLine {
		s = string(r[:keptLine-1]) + "…"
	}
	return s
}

// WithLog is detail, the text of a failed up or wait whose cause is err, once the
// container it is about was replaced: without the advice to read a log that is
// gone, and with the end of that log, which only admins of the host may read.
func WithLog(err error, detail string) string {
	var k keptLog
	if !errors.As(err, &k) {
		return detail
	}
	detail = itsLog.ReplaceAllString(detail, "")
	if k.log == "" {
		return detail + "\nThe log of container " + k.name + " was empty or could not be read, and is gone with the container."
	}
	return detail + "\nThe end of the log of container " + k.name + ", which is gone with it: " + errcode.AdminsOnly + "\n" + k.log
}
