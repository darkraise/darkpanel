package services

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

const (
	journalPageEntries  = 1000
	journalPageBytes    = 2 << 20 // of encoded entries
	journalMessageBytes = 8192
	journalProbeTime    = 5 * time.Second
	journalFollowers    = 8
	followLinesDefault  = 100
	followLinesMax      = 500
	substringMax        = 256
	// journalLeftOut is the message of an entry whose own was cut off whole.
	journalLeftOut = "An entry that is too long to show was left out."
)

// JournalQuery filters services.journal.query. A page runs from the newest
// matching entry back; cursor continues from the last entry of the page
// before.
type JournalQuery struct {
	Unit      string `json:"unit,omitempty" jsonschema_description:"Only entries of this unit, such as nginx.service."`
	Priority  *int   `json:"priority,omitempty" jsonschema:"minimum=0,maximum=7" jsonschema_description:"Only entries of this priority and more urgent ones: 0 emergency, 3 error, 4 warning, 6 information, 7 debug."`
	Since     int64  `json:"since,omitempty" jsonschema:"minimum=0" jsonschema_description:"Only entries from this time on, in seconds since the epoch, as date +%s prints them."`
	Until     int64  `json:"until,omitempty" jsonschema:"minimum=0" jsonschema_description:"Only entries up to this time, in seconds since the epoch."`
	Substring string `json:"substring,omitempty" jsonschema:"maxLength=256" jsonschema_description:"Only entries whose message holds this text, in any case."`
	Cursor    string `json:"cursor,omitempty" jsonschema:"maxLength=512" jsonschema_description:"The cursor of the page before: only older entries are returned. A page holds at most 1000."`
}

// JournalFollow filters the services.journal-follow stream, which starts
// with the last lines entries before following.
type JournalFollow struct {
	Unit      string `json:"unit,omitempty" jsonschema_description:"Only entries of this unit, such as nginx.service."`
	Priority  *int   `json:"priority,omitempty" jsonschema:"minimum=0,maximum=7" jsonschema_description:"Only entries of this priority and more urgent ones: 0 emergency, 3 error, 4 warning, 6 information, 7 debug."`
	Since     int64  `json:"since,omitempty" jsonschema:"minimum=0" jsonschema_description:"Only entries from this time on, in seconds since the epoch, as date +%s prints them."`
	Substring string `json:"substring,omitempty" jsonschema:"maxLength=256" jsonschema_description:"Only entries whose message holds this text, in any case."`
	Lines     int    `json:"lines,omitempty" jsonschema:"minimum=0,maximum=500" jsonschema_description:"How many entries to start with, at most 500; 100 when omitted or 0."`
}

// Entry is one journal entry.
type Entry struct {
	Time      int64  `json:"time"` // microseconds since the epoch
	Priority  *int   `json:"priority" jsonschema:"nullable"`
	Unit      string `json:"unit,omitempty"`
	PID       int    `json:"pid,omitempty"`
	Message   string `json:"message"` // at most 8 KiB
	Truncated bool   `json:"truncated,omitempty"`
}

// JournalPage is the answer of services.journal.query.
type JournalPage struct {
	Entries []Entry `json:"entries"`
	More    bool    `json:"more"`
	Cursor  string  `json:"cursor,omitempty"` // set when more is
}

// OwnUnits are Darkpanel's own units. Their journals carry what the daemons
// log, which is for admins. Each of ownUnitPrefixes names transient units
// that run the darkpanel binary too: the agent's own tasks and the update
// and rollback runners. A job unit's output belongs to the job's author and
// is not one of them.
var OwnUnits = []string{"darkpanel-agent.service", "darkpanel-controller.service", "darkpanel-update-recover.service", "darkpanel-rollback.service",
	"darkpanel-restart.service"}

var ownUnitPrefixes = []string{"darkpanel-task-", "darkpanel-update-", "darkpanel-rollback-"}

func isOwnUnit(name string) bool {
	for _, prefix := range ownUnitPrefixes {
		if rest, ok := strings.CutPrefix(name, prefix); ok && strings.HasSuffix(rest, ".service") {
			return true
		}
	}
	return slices.Contains(OwnUnits, name)
}

// journalState is what the journal reads keep for the agent's life: the
// pattern probe, run on first use, and the open followers.
type journalState struct {
	probe     sync.Once
	grep      bool
	mu        sync.Mutex
	followers int
}

func (m module) journalReads() []core.ActionDef {
	return []core.ActionDef{core.DefineRead[JournalQuery, JournalPage](core.ActionSpec{
		Name: ID + ".journal.query", Version: 1, Class: core.ClassRead, Side: core.SideAgent,
		Summary: "Read a page of journal entries by unit, priority, time range and message text.",
	}, queryHandler{m: m})}
}

// Streams lists the module's streams: services.journal-follow follows the
// journal. It is not services.journal, whose CLI command would clash with
// services.journal.query's.
func (m module) Streams() []core.StreamDef {
	return []core.StreamDef{core.DefineStream("journal-follow", m.follow)}
}

// filter is a checked query or follow.
type filter struct {
	args      platform.JournalArgs
	substring string // matched in the agent; "" when journalctl matches
	// dropOwn skips the entries of Darkpanel's own units, for a caller below
	// admin: a slice's journal holds its services' entries, so naming another
	// unit does not keep them out.
	dropOwn bool
}

// checkFilter validates the filters both reads take and builds their
// journalctl arguments. Below admin scope it refuses a unit filter naming
// one of Darkpanel's own units.
func (m module) checkFilter(ctx context.Context, env core.Env, unit string, priority *int, since int64, substring string) (filter, error) {
	f := filter{args: platform.JournalArgs{Priority: -1, Since: since}}
	f.dropOwn = !env.Principal.HostAccess().On(env.HostID).Allows(core.ScopeAdmin)
	if unit != "" {
		if err := checkUnitName(unit); err != nil {
			return filter{}, err
		}
		if f.dropOwn && isOwnUnit(unit) {
			return filter{}, core.Definite(errcode.New(errcode.Forbidden, "the Darkpanel service logs need admin scope"))
		}
		f.args.Unit = unit
	}
	if priority != nil {
		if *priority < 0 || *priority > 7 {
			return filter{}, invalid("/priority", "priority is 0 (emergency) to 7 (debug)")
		}
		f.args.Priority = *priority
	}
	if since < 0 {
		return filter{}, invalid("/since", "since is seconds since the epoch")
	}
	if substring != "" {
		if len(substring) > substringMax || !utf8.ValidString(substring) || strings.ContainsFunc(substring, isControl) {
			return filter{}, invalid("/substring", fmt.Sprintf("substring is at most %d characters of text without control characters", substringMax))
		}
		// journalctl tells the case of letters beyond ASCII apart.
		if ascii(substring) && m.grepSupported(ctx, env) {
			f.args.Grep = literalPattern(substring)
		} else {
			f.substring = strings.ToLower(substring)
		}
	}
	return f, nil
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

func ascii(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > unicode.MaxASCII })
}

// literalPattern quotes s for PCRE2 as \Q<s>\E. An \E inside s would end
// the quote, so each one becomes \E (end), \\E (a backslash and an E) and
// \Q (quote again).
func literalPattern(s string) string {
	return `\Q` + strings.ReplaceAll(s, `\E`, `\E\\E\Q`) + `\E`
}

// grepSupported runs the pattern probe once and reports its answer.
func (m module) grepSupported(ctx context.Context, env core.Env) bool {
	m.journal.probe.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), journalProbeTime)
		defer cancel()
		res, err := env.Exec.Run(ctx, core.Cmd{Path: platform.JournalctlPath, Args: platform.JournalctlProbe()})
		// The probe matches nothing, and journalctl exits 1 for that too:
		// only an error on stderr says it cannot match patterns.
		m.journal.grep = err == nil && (res.ExitCode == 0 || res.ExitCode == 1) && len(bytes.TrimSpace(res.Stderr)) == 0
	})
	return m.journal.grep
}

// rawEntry is one line of journalctl's JSON output. A field is a string,
// an array of byte values when it is not text, or an array of either when
// the entry holds it more than once.
type rawEntry struct {
	Cursor   string          `json:"__CURSOR"`
	Realtime string          `json:"__REALTIME_TIMESTAMP"`
	Priority json.RawMessage `json:"PRIORITY"`
	Unit     json.RawMessage `json:"_SYSTEMD_UNIT"`
	PID      json.RawMessage `json:"_PID"`
	Message  json.RawMessage `json:"MESSAGE"`
}

// readEntry is a line of journalctl's output: its entry, the full message and
// its cursor. cut says that the line was longer than Stream delivers; what
// stood behind the cut is then empty.
type readEntry struct {
	Entry
	text   string
	cursor string
	cut    bool
}

// entryReader decodes journalctl's lines in their order. time is the time of
// the entry before, or where the read began; it stands in for one that was
// cut off.
type entryReader struct{ time int64 }

// readFrom is an entryReader for the entries next to cursor, or, without
// one, next to now.
func readFrom(cursor string) *entryReader {
	if t := cursorTime(cursor); t > 0 {
		return &entryReader{time: t}
	}
	return &entryReader{time: time.Now().UnixMicro()}
}

// cursorTime is the time of the entry at cursor in microseconds since the
// epoch, or 0.
func cursorTime(cursor string) int64 {
	for part := range strings.SplitSeq(cursor, ";") {
		if hex, ok := strings.CutPrefix(part, "t="); ok {
			t, _ := strconv.ParseInt(hex, 16, 64)
			return t
		}
	}
	return 0
}

// parse decodes a line; one that is not an entry reports false.
func (r *entryReader) parse(line []byte) (readEntry, bool) {
	var raw rawEntry
	cut := json.Unmarshal(line, &raw) != nil
	if cut {
		var ok bool
		if raw, ok = cutEntry(line); !ok {
			return readEntry{}, false
		}
	} else if raw.Cursor == "" {
		return readEntry{}, false
	}
	t, _ := strconv.ParseInt(raw.Realtime, 10, 64)
	if t <= 0 {
		t = cursorTime(raw.Cursor)
	}
	if t <= 0 {
		t = r.time
	}
	r.time = t
	e := readEntry{Entry: Entry{Time: t, Unit: fieldText(raw.Unit)}, text: fieldText(raw.Message), cursor: raw.Cursor, cut: cut}
	if p, err := strconv.Atoi(fieldText(raw.Priority)); err == nil {
		e.Priority = &p
	}
	e.PID, _ = strconv.Atoi(fieldText(raw.PID))
	e.Message, e.Truncated = truncate(e.text, journalMessageBytes)
	if cut {
		e.Truncated = true
		if e.Message == "" {
			e.Message = journalLeftOut
		}
	}
	return e, true
}

// cutEntry reads the fields before the cut of a line that Stream cut.
// journalctl's order of the fields differs from entry to entry, so any of
// them can be missing. A line that is no object reports false.
func cutEntry(line []byte) (rawEntry, bool) {
	dec := json.NewDecoder(bytes.NewReader(line))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return rawEntry{}, false
	}
	fields := map[string]json.RawMessage{}
	for {
		token, err := dec.Token()
		if err != nil {
			break
		}
		name, _ := token.(string)
		start := dec.InputOffset()
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			if name == "MESSAGE" {
				fields[name] = mendValue(bytes.TrimLeft(line[start:], ": "))
			}
			break
		}
		fields[name] = value
	}
	return rawEntry{
		Cursor: fieldText(fields["__CURSOR"]), Realtime: fieldText(fields["__REALTIME_TIMESTAMP"]),
		Priority: fields["PRIORITY"], Unit: fields["_SYSTEMD_UNIT"], PID: fields["_PID"], Message: fields["MESSAGE"],
	}, true
}

// mendValue closes a text or a list of byte values that was cut, and is nil
// for anything else.
func mendValue(cut []byte) json.RawMessage {
	switch {
	case len(cut) == 0:
	case cut[0] == '[':
		if i := bytes.LastIndexByte(cut, ','); i > 0 {
			return append(bytes.Clone(cut[:i]), ']')
		}
	case cut[0] == '"':
		// The cut may stand within an escape of at most 12 bytes, a pair of
		// \uXXXX.
		for n := len(cut); n > 0 && n >= len(cut)-12; n-- {
			if t := append(bytes.Clone(cut[:n]), '"'); json.Valid(t) {
				return t
			}
		}
	}
	return nil
}

// fieldText is a field's value as text: the first value of a repeated
// field, and invalid UTF-8 replaced.
func fieldText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.ToValidUTF8(s, "�")
	}
	var b []uint8
	if json.Unmarshal(raw, &b) == nil {
		return strings.ToValidUTF8(string(b), "�")
	}
	var many []json.RawMessage
	if json.Unmarshal(raw, &many) == nil && len(many) > 0 {
		return fieldText(many[0])
	}
	return ""
}

// truncate cuts s to at most n bytes at a character boundary. What it cuts is
// a copy, which does not keep the whole of a long s in memory.
func truncate(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.Clone(s[:n]), true
}

// shows reports whether e is shown: not one of the own units' entries dropOwn
// skips, nor cut before it named its unit, and its full message holds the
// lowercased substring, as journalctl's caseless --grep does.
func (f filter) shows(e readEntry) bool {
	if f.dropOwn && (isOwnUnit(e.Unit) || e.Unit == "" && e.cut) {
		return false
	}
	return f.substring == "" || strings.Contains(strings.ToLower(e.text), f.substring)
}

// journalQueryTime bounds a query. Tests shorten it.
var journalQueryTime = 10 * time.Second

var (
	errPageFull    = errors.New("services: the page is full")
	errPageStart   = errors.New("services: the page reached its start time")
	errQueryTimout = errors.New("services: the journal query ran out of time")
)

type queryHandler struct{ m module }

// Read reads one page: at most 1000 entries and 2 MiB of encoded entries,
// newest first, within 10 seconds. A page cut short by either limit or by
// the time says more, with the cursor of the last entry read.
func (h queryHandler) Read(ctx context.Context, env core.Env, in JournalQuery) (JournalPage, error) {
	f, err := h.m.checkFilter(ctx, env, in.Unit, in.Priority, in.Since, in.Substring)
	if err != nil {
		return JournalPage{}, err
	}
	if in.Until < 0 || (in.Until > 0 && in.Until < in.Since) {
		return JournalPage{}, invalid("/until", "until is seconds since the epoch, not before since")
	}
	if in.Cursor != "" && !platform.JournalCursorPattern.MatchString(in.Cursor) {
		return JournalPage{}, invalid("/cursor", "cursor is not a journal cursor")
	}
	f.args.Until, f.args.AfterCursor, f.args.Reverse = in.Until, in.Cursor, true
	if in.Cursor != "" {
		f.args.Since = 0
	}
	if f.substring == "" && !f.dropOwn {
		// journalctl counts every entry it prints, the ones the agent skips
		// included; with none skipped, one more entry than a page says
		// whether there is more.
		f.args.Lines = journalPageEntries + 1
	}

	ctx, cancel := context.WithTimeoutCause(ctx, journalQueryTime, errQueryTimout)
	defer cancel()
	page := JournalPage{Entries: []Entry{}}
	size, last := 0, ""
	entries := readFrom(in.Cursor)
	if in.Cursor == "" && in.Until > 0 {
		entries.time = min(entries.time, in.Until*1_000_000)
	}
	err = env.Exec.Stream(ctx, platform.JournalctlPath, platform.JournalctlRead(f.args), func(line []byte) error {
		e, ok := entries.parse(line)
		if !ok {
			return nil
		}
		if in.Cursor != "" && e.Time < in.Since*1_000_000 {
			return errPageStart
		}
		if !f.shows(e) {
			last = cmp.Or(e.cursor, last)
			return nil
		}
		enc, err := json.Marshal(e.Entry)
		if err != nil {
			return err
		}
		if len(page.Entries) == journalPageEntries || size+len(enc)+1 > journalPageBytes {
			return errPageFull
		}
		page.Entries = append(page.Entries, e.Entry)
		size += len(enc) + 1
		last = cmp.Or(e.cursor, last)
		return nil
	})
	switch {
	case len(page.Entries) == 0 && f.foundNothing(err), errors.Is(err, errPageStart):
	case errors.Is(err, errPageFull):
		page.More, page.Cursor = true, last
	case err != nil && errors.Is(context.Cause(ctx), errQueryTimout) && last != "":
		page.More, page.Cursor = true, last
	case err != nil && errors.Is(context.Cause(ctx), errQueryTimout):
		return JournalPage{}, errcode.New(errcode.DeadlineExceeded, fmt.Sprintf("no entry was found within %s; name a unit or a shorter time, and search again", core.InWords(journalQueryTime)))
	case err != nil:
		return JournalPage{}, fmt.Errorf("services: read the journal: %w", err)
	}
	return page, nil
}

// foundNothing reports whether err is only journalctl --grep's exit when
// nothing matched: 1, without a word.
func (f filter) foundNothing(err error) bool {
	var exit *platform.StreamExit
	return f.args.Grep != "" && errors.As(err, &exit) && exit.Code == 1 && exit.Stderr == ""
}

// follow emits the last p.Lines entries, then each new one, until the
// reader goes away; journalctl ends with ctx. Below admin, own units'
// entries among those p.Lines are skipped, not replaced by older ones. A
// host serves at most eight followers.
func (m module) follow(ctx context.Context, env core.Env, p JournalFollow, emit func(Entry) error) error {
	f, err := m.checkFilter(ctx, env, p.Unit, p.Priority, p.Since, p.Substring)
	if err != nil {
		return err
	}
	switch {
	case p.Lines < 0 || p.Lines > followLinesMax:
		return invalid("/lines", fmt.Sprintf("lines is 0 to %d", followLinesMax))
	case p.Lines == 0:
		f.args.Lines = followLinesDefault
	default:
		f.args.Lines = p.Lines
	}
	release, err := m.journal.takeFollower()
	if err != nil {
		return err
	}
	defer release()
	started := time.Now()
	last, cursor, err := f.last(ctx, env)
	if err == nil {
		for _, e := range slices.Backward(last) {
			if err = emit(e); err != nil {
				break
			}
		}
	}
	if err == nil {
		f.args.Lines, f.args.Follow = 0, true
		if f.args.AfterCursor = cursor; cursor != "" {
			f.args.Since = 0
		} else {
			f.args.Since = max(f.args.Since, started.Unix())
		}
		next := readFrom(cursor)
		err = env.Exec.Stream(ctx, platform.JournalctlPath, platform.JournalctlRead(f.args), func(line []byte) error {
			e, ok := next.parse(line)
			if !ok || !f.shows(e) {
				return nil
			}
			return emit(e.Entry)
		})
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// last reads the last f.args.Lines entries, newest first, without those that
// are not shown, and the cursor of the newest, "" when there is none.
func (f filter) last(ctx context.Context, env core.Env) (entries []Entry, newest string, err error) {
	f.args.Reverse = true
	read := readFrom("")
	err = env.Exec.Stream(ctx, platform.JournalctlPath, platform.JournalctlRead(f.args), func(line []byte) error {
		e, ok := read.parse(line)
		if !ok {
			return nil
		}
		if newest == "" && e.cursor != "" {
			// Entries before this one lost their cursor to a cut; the follow
			// starts after this one and gives them.
			newest, entries = e.cursor, nil
		}
		if f.shows(e) {
			entries = append(entries, e.Entry)
		}
		return nil
	})
	if newest == "" && f.foundNothing(err) {
		err = nil
	}
	return entries, newest, err
}

// takeFollower counts one more follower, or answers core.stream_limit at
// eight.
func (s *journalState) takeFollower() (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.followers >= journalFollowers {
		return nil, errcode.New(errcode.StreamLimit, fmt.Sprintf("this host follows its journal %d times, the most allowed; close one first", journalFollowers))
	}
	s.followers++
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			s.followers--
			s.mu.Unlock()
		})
	}, nil
}
