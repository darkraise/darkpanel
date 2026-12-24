package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/platform"
)

// fakeJournal is a core.Runner standing in for journalctl: Stream prints
// its entries, applying --lines and --grep, the latter as a caseless Go
// regexp (RE2 reads \Q...\E as PCRE2 does). With --follow it prints later
// and then waits for ctx.
type fakeJournal struct {
	grep    bool             // the probe's answer
	entries []map[string]any // newest first
	raw     map[int]string   // the lines to print for these of entries instead
	later   []map[string]any // logged once a follow began, oldest first
	hangs   bool             // a query searches on after its entries

	mu      sync.Mutex
	probes  int
	streams [][]string
	started chan struct{} // one value per follow that printed its entries
	ended   chan struct{} // one value per follow ended by its ctx
}

func (f *fakeJournal) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cmd.Path != platform.JournalctlPath || !slices.Equal(cmd.Args, platform.JournalctlProbe()) {
		return core.CmdResult{}, fmt.Errorf("unexpected run %s %v", cmd.Path, cmd.Args)
	}
	f.probes++
	if !f.grep {
		return core.CmdResult{ExitCode: 1, Stderr: []byte("Compiled without pattern matching support")}, nil
	}
	return core.CmdResult{ExitCode: 1}, nil // the probe matches nothing
}

func (f *fakeJournal) Stream(ctx context.Context, path string, args []string, onLine func([]byte) error) error {
	if path != platform.JournalctlPath {
		return fmt.Errorf("unexpected stream %s", path)
	}
	f.mu.Lock()
	f.streams = append(f.streams, args)
	f.mu.Unlock()
	var re *regexp.Regexp
	lines, since, cursor := -1, false, false
	for _, a := range args {
		name, value, _ := strings.Cut(a, "=")
		switch name {
		case "--grep":
			re = regexp.MustCompile("(?i)" + value)
		case "--lines":
			lines, _ = strconv.Atoi(value)
		case "--since":
			since = true
		case "--after-cursor":
			cursor = true
		}
	}
	if since && cursor {
		return &platform.StreamExit{Path: path, Code: 1, Stderr: "Please specify only one of --since=, --cursor=, and --after-cursor=."}
	}
	entries := f.entries
	if slices.Contains(args, "--follow") {
		entries = f.later
	}
	shown := 0
	for i, e := range entries {
		if shown == lines {
			break
		}
		if re != nil && !re.MatchString(e["MESSAGE"].(string)) {
			continue
		}
		shown++
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if raw, ok := f.raw[i]; ok {
			line = []byte(raw)
		}
		if err := onLine(line); err != nil {
			return err
		}
	}
	if slices.Contains(args, "--follow") {
		f.started <- struct{}{}
		<-ctx.Done()
		f.ended <- struct{}{}
		return fmt.Errorf("platform: %s: %w", path, ctx.Err())
	}
	if f.hangs {
		<-ctx.Done()
		return fmt.Errorf("platform: %s: %w", path, ctx.Err())
	}
	if re != nil && shown == 0 {
		return &platform.StreamExit{Path: path, Code: 1}
	}
	return nil
}

func (*fakeJournal) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("fakeJournal: Pipe is not faked")
}

func (f *fakeJournal) lastStream() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.streams[len(f.streams)-1]
}

// entry is a journalctl JSON line with message msg; i makes its time and
// cursor unique.
func entry(i int, msg string) map[string]any {
	return map[string]any{
		"__CURSOR":              fmt.Sprintf("s=0a1b;i=%x;b=2c3d;m=%x;t=%x;x=4e5f", i, i, i),
		"__REALTIME_TIMESTAMP":  fmt.Sprint(1764000000000000 + int64(i)),
		"__MONOTONIC_TIMESTAMP": "12345",
		"_BOOT_ID":              "0123456789abcdef",
		"PRIORITY":              "6",
		"_SYSTEMD_UNIT":         "nginx.service",
		"_PID":                  "4242",
		"MESSAGE":               msg,
	}
}

// journalRig reads as an admin, who sees every unit's entries; the scope
// tests set their own principal.
func journalRig(f *fakeJournal) (module, core.Env) {
	return module{journal: &journalState{}}, core.Env{Exec: f, Principal: journalAdmin}
}

var (
	journalAdmin    = core.Principal{Actor: "user:admin", UserID: "admin", Scope: core.ScopeAdmin}
	journalReader   = core.Principal{Actor: "user:r", UserID: "r", Access: core.Access{All: core.ScopeRead}}
	journalOperator = core.Principal{Actor: "user:o", UserID: "o", Access: core.Access{All: core.ScopeOperate}}
	// journalHostAdmin is an admin on this host only, as the agent decodes
	// a member's host scope.
	journalHostAdmin = core.Principal{Actor: "user:h", UserID: "h", Access: core.Access{All: core.ScopeAdmin}}
)

// unitEntry is entry(i, msg) logged by unit.
func unitEntry(i int, unit, msg string) map[string]any {
	e := entry(i, msg)
	e["_SYSTEMD_UNIT"] = unit
	return e
}

func query(t *testing.T, m module, env core.Env, in JournalQuery) JournalPage {
	t.Helper()
	page, err := queryHandler{m: m}.Read(context.Background(), env, in)
	if err != nil {
		t.Fatalf("query %+v: %v", in, err)
	}
	return page
}

func TestJournalQueryPage(t *testing.T) {
	t.Run("a page holds 1000 entries", func(t *testing.T) {
		f := &fakeJournal{}
		for i := range 1500 {
			f.entries = append(f.entries, entry(i, fmt.Sprintf("line %d", i)))
		}
		m, env := journalRig(f)
		page := query(t, m, env, JournalQuery{Unit: "nginx.service"})
		if len(page.Entries) != 1000 || !page.More || page.Cursor != f.entries[999]["__CURSOR"] {
			t.Fatalf("page: %d entries, more %v, cursor %q; want 1000, true, the 1000th entry's", len(page.Entries), page.More, page.Cursor)
		}
		e := page.Entries[0]
		if e.Time != 1764000000000000 || e.Priority == nil || *e.Priority != 6 || e.Unit != "nginx.service" || e.PID != 4242 || e.Message != "line 0" || e.Truncated {
			t.Errorf("first entry = %+v", e)
		}
		args := f.lastStream()
		for _, want := range []string{"--unit=nginx.service", "--reverse", "--lines=1001", "--output=json", "--no-pager"} {
			if !slices.Contains(args, want) {
				t.Errorf("journalctl %v lacks %s", args, want)
			}
		}

		next := query(t, m, env, JournalQuery{Cursor: page.Cursor, Priority: new(3), Since: 1764000000, Until: 1764003600})
		args = f.lastStream()
		for _, want := range []string{"--after-cursor=" + page.Cursor, "--priority=3", "--until=@1764003600"} {
			if !slices.Contains(args, want) {
				t.Errorf("journalctl %v lacks %s", args, want)
			}
		}
		if len(next.Entries) != 1000 {
			t.Errorf("next page has %d entries", len(next.Entries))
		}
	})
	t.Run("a further page ends at its start time", func(t *testing.T) {
		f := &fakeJournal{entries: []map[string]any{entry(2, "two"), entry(1, "one"), entry(-1, "before"), entry(-2, "long before")}}
		m, env := journalRig(f)
		page := query(t, m, env, JournalQuery{Since: 1764000000, Cursor: "s=0a1b;i=3"})
		if len(page.Entries) != 2 || page.More {
			t.Errorf("page = %+v, want the two entries since the start time", page)
		}
	})
	t.Run("a page ends before 2 MiB", func(t *testing.T) {
		f := &fakeJournal{}
		msg := strings.Repeat("x", 4000)
		for i := range 3 << 20 / 4000 {
			f.entries = append(f.entries, entry(i, msg))
		}
		m, env := journalRig(f)
		page := query(t, m, env, JournalQuery{})
		size := 0
		for _, e := range page.Entries {
			b, _ := json.Marshal(e)
			size += len(b) + 1
		}
		if !page.More || page.Cursor == "" || size > 2<<20 || size < 2<<20-5000 || len(page.Entries) >= 1000 {
			t.Errorf("page: %d entries of %d bytes, more %v, cursor %q; want it to end just before 2 MiB with more", len(page.Entries), size, page.More, page.Cursor)
		}
	})
	t.Run("the last page says no more", func(t *testing.T) {
		f := &fakeJournal{entries: []map[string]any{entry(1, "one"), entry(2, "two")}}
		m, env := journalRig(f)
		page := query(t, m, env, JournalQuery{})
		if len(page.Entries) != 2 || page.More || page.Cursor != "" {
			t.Errorf("page = %+v", page)
		}
	})
	t.Run("filters are checked", func(t *testing.T) {
		m, env := journalRig(&fakeJournal{})
		for _, in := range []JournalQuery{
			{Unit: "nginx"}, {Unit: "--file=/x.service"}, {Priority: new(8)}, {Since: -1},
			{Since: 20, Until: 10}, {Cursor: "s=1;--file"}, {Substring: "a\nb"}, {Substring: strings.Repeat("a", 257)},
		} {
			_, err := queryHandler{m: m}.Read(context.Background(), env, in)
			if codeOf(err) != errcode.InvalidInput {
				t.Errorf("query %+v: err %v, want invalid_input", in, err)
			}
		}
	})
}

func TestJournalQueryRunsOutOfTime(t *testing.T) {
	was := journalQueryTime
	journalQueryTime = 20 * time.Millisecond
	t.Cleanup(func() { journalQueryTime = was })
	m, env := journalRig(&fakeJournal{hangs: true})
	_, err := queryHandler{m: m}.Read(context.Background(), env, JournalQuery{})
	wantCode(t, "a query that finds nothing in its time", err, errcode.DeadlineExceeded)
	if d := errcode.From(err).Detail; d != "no entry was found within 20ms; name a unit or a shorter time, and search again" {
		t.Errorf("detail %q", d)
	}
	m, env = journalRig(&fakeJournal{hangs: true, entries: []map[string]any{entry(1, "found")}})
	if page := query(t, m, env, JournalQuery{}); len(page.Entries) != 1 || !page.More {
		t.Errorf("page %+v, want what was found and more to come", page)
	}
}

func TestJournalTruncates(t *testing.T) {
	ten := strings.Repeat("y", 10<<10)
	wide := strings.Repeat("é", 5000) // 2 bytes each
	f := &fakeJournal{entries: []map[string]any{entry(1, ten), entry(2, wide), entry(3, "short")}}
	m, env := journalRig(f)
	page := query(t, m, env, JournalQuery{})
	if e := page.Entries[0]; len(e.Message) != 8192 || !e.Truncated || e.Message != ten[:8192] {
		t.Errorf("10 KiB message: %d bytes, truncated %v; want 8192, true", len(e.Message), e.Truncated)
	}
	if e := page.Entries[1]; len(e.Message) != 8192 || !e.Truncated || !strings.HasSuffix(e.Message, "é") {
		t.Errorf("wide message: %d bytes, truncated %v; want 8192 of whole characters", len(e.Message), e.Truncated)
	}
	if e := page.Entries[2]; e.Message != "short" || e.Truncated {
		t.Errorf("short message = %+v", e)
	}

	// A message that is not text arrives as byte values; a repeated field
	// as an array.
	raw := entry(4, "")
	raw["MESSAGE"] = []int{104, 105, 0xff}
	raw["_SYSTEMD_UNIT"] = []string{"cron.service", "other.service"}
	line, _ := json.Marshal(raw)
	e, ok := readFrom("").parse(line)
	if !ok || e.Message != "hi�" || e.Unit != "cron.service" {
		t.Errorf("parse(%s) = %+v, %v", line, e, ok)
	}
	for _, line := range []string{"-- No entries --", `{"MESSAGE":"no entry"}`} {
		if e, ok := readFrom("").parse([]byte(line)); ok {
			t.Errorf("parse(%s) = %+v, want no entry", line, e)
		}
	}
}

func TestJournalCutLine(t *testing.T) {
	const head = `{"__CURSOR":"s=1;t=11", "__REALTIME_TIMESTAMP":"17","PRIORITY":"3","MESSAGE" : `
	for cut, want := range map[string]string{
		`"it says \"no`:            `it says "no`,
		`"it says \`:               "it says ",
		`"tab \u00`:                "tab ",
		`"smile \ud83d\ude`:        "smile \uFFFD",
		"\"half a \xc3":            "half a \uFFFD",
		`[27, 91, 51, 109, 104, 1`: "\x1b[3mh",
		`[27`:                      journalLeftOut,
	} {
		e, ok := readFrom("").parse([]byte(head + cut))
		if !ok || e.cursor != "s=1;t=11" || e.Time != 17 || e.Priority == nil || e.Message != want || !e.Truncated {
			t.Errorf("a line cut at %s: %+v, %v; want the message %q, truncated", cut, e, ok, want)
		}
	}

	// journalctl's order of the fields differs from entry to entry.
	for line, want := range map[string]readEntry{
		`{"__REALTIME_TIMESTAMP":"17","_SYSTEMD_UNIT":"a.service","MESSAGE":"no cursor`: {Entry: Entry{Time: 17, Unit: "a.service", Message: "no cursor"}},
		`{"__CURSOR":"s=1;t=1f;x=2","_SYSTEMD_UNIT":"a.service","MESSAGE":"no time`:     {Entry: Entry{Time: 31, Unit: "a.service", Message: "no time"}, cursor: "s=1;t=1f;x=2"},
		`{"__CURSOR":"s=1;t=1f;x=2","__REALTIME_TIMESTAMP":"17","MESSAGE":"no unit`:     {Entry: Entry{Time: 17, Message: "no unit"}, cursor: "s=1;t=1f;x=2"},
		`{"MESSAGE":"nothing`:                          {Entry: Entry{Time: 99, Message: "nothing"}},
		`{"_SYSTEMD_UNIT":"a.service","__REALTIME_TIM`: {Entry: Entry{Time: 99, Unit: "a.service", Message: journalLeftOut}},
	} {
		e, ok := (&entryReader{time: 99}).parse([]byte(line))
		if !ok || !e.cut || !e.Truncated || e.Time != want.Time || e.Unit != want.Unit || e.Message != want.Message || e.cursor != want.cursor {
			t.Errorf("parse(%s) = %+v, %v; want %+v, cut", line, e, ok, want)
		}
		if got := (filter{dropOwn: true}).shows(e); got != (want.Unit != "") || !(filter{}).shows(e) {
			t.Errorf("%s: shown below admin %v; a cut entry of an unknown unit is for admins alone", line, got)
		}
	}
	long := entry(1, strings.Repeat("x", 9000))
	delete(long, "_SYSTEMD_UNIT")
	line, _ := json.Marshal(long)
	if e, ok := readFrom("").parse(line); !ok || !e.Truncated || !(filter{dropOwn: true}).shows(e) {
		t.Error("a whole entry of no unit is for everyone, however long its message is")
	}
}

func TestJournalReadsPastCutLines(t *testing.T) {
	const cut = `{"PRIORITY":"6","MESSAGE":"too long`
	f := &fakeJournal{raw: map[int]string{0: cut, 2: cut}, entries: []map[string]any{nil, entry(2, "two"), nil, entry(1, "one"), entry(-1, "before")}}
	m, env := journalRig(f)
	since := int64(1764000000)
	page := query(t, m, env, JournalQuery{Since: since, Cursor: "s=0a1b;t=" + strconv.FormatInt(since*1_000_000+3, 16)})
	var got []string
	for _, e := range page.Entries {
		got = append(got, fmt.Sprint(e.Time-since*1_000_000, " ", e.Message))
	}
	if want := []string{"3 too long", "2 two", "2 too long", "1 one"}; !slices.Equal(got, want) || page.More {
		t.Errorf("page %q, more %v; want %q, the last one", got, page.More, want)
	}

	entries, newest, err := filter{}.last(context.Background(), env)
	if err != nil || newest != f.entries[1]["__CURSOR"] || len(entries) != 4 || entries[0].Message != "two" {
		t.Errorf("last = %+v, %q, %v; want the entries from the newest with a cursor back", entries, newest, err)
	}
}

func TestJournalSubstring(t *testing.T) {
	const sub = `a(b[c.d\E`
	fixture := []map[string]any{
		entry(1, `x A(B[C.D\e y`), // the substring in another case
		entry(2, `a(b[c.d`),       // no \E
		entry(3, `aXb[c.d\E`),     // "." is no wildcard and "(" no group
		entry(4, `a(b[c.d\E`),
		entry(5, `a(b[cxd\E`),
	}
	want := []string{`x A(B[C.D\e y`, `a(b[c.d\E`}
	for _, tc := range []struct {
		name string
		grep bool
	}{{"journalctl matches", true}, {"the agent matches", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeJournal{grep: tc.grep, entries: fixture}
			m, env := journalRig(f)
			page := query(t, m, env, JournalQuery{Substring: sub})
			var got []string
			for _, e := range page.Entries {
				got = append(got, e.Message)
			}
			if !slices.Equal(got, want) {
				t.Errorf("messages = %q, want %q", got, want)
			}
			args := f.lastStream()
			hasGrep := slices.Contains(args, `--grep=\Qa(b[c.d\E\\E\Q\E`) && slices.Contains(args, "--case-sensitive=no")
			if hasGrep != tc.grep {
				t.Errorf("journalctl %v: --grep given %v, want %v", args, hasGrep, tc.grep)
			}
			if !tc.grep && slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--lines=") }) {
				t.Errorf("journalctl %v limits lines while the agent filters", args)
			}
			if page := query(t, m, env, JournalQuery{Substring: "nowhere"}); len(page.Entries) != 0 || page.More {
				t.Errorf("a substring found nowhere: %+v", page)
			}
			if f.probes != 1 {
				t.Errorf("probed %d times, want once", f.probes)
			}
		})
	}
	if got := literalPattern(`\E\E`); got != `\Q\E\\E\Q\E\\E\Q\E` {
		t.Errorf("literalPattern = %s", got)
	}
}

func TestJournalSubstringBeyondASCII(t *testing.T) {
	f := &fakeJournal{grep: true, entries: []map[string]any{entry(1, "Größe Übung ổn định"), entry(2, "nothing")}}
	m, env := journalRig(f)
	if page := query(t, m, env, JournalQuery{Substring: "übung"}); len(page.Entries) != 1 {
		t.Errorf("entries %+v, want the one with Übung", page.Entries)
	}
	if args := f.lastStream(); slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--grep=") }) {
		t.Errorf("journalctl %v matches, which tells ü and Ü apart", args)
	}
}

func TestJournalFollowLimit(t *testing.T) {
	f := &fakeJournal{entries: []map[string]any{entry(1, "booted")}, started: make(chan struct{}, 16), ended: make(chan struct{}, 16)}
	m, env := journalRig(f)
	run := m.Streams()[0].Run
	follow := func(ctx context.Context, params string, events chan<- Entry) error {
		return run(ctx, env, json.RawMessage(params), func(e any) error {
			events <- e.(Entry)
			return nil
		})
	}

	var cancels []context.CancelFunc
	done := make(chan error, 16)
	events := make(chan Entry, 16)
	for range 8 {
		ctx, cancel := context.WithCancel(context.Background())
		cancels = append(cancels, cancel)
		go func() { done <- follow(ctx, `{"unit":"nginx.service"}`, events) }()
	}
	for range 8 {
		select {
		case <-f.started:
		case err := <-done:
			t.Fatalf("a follower ended: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("eight followers did not start")
		}
	}
	if e := <-events; e.Message != "booted" {
		t.Errorf("event = %+v", e)
	}

	ninth, stop := context.WithTimeout(context.Background(), 2*time.Second)
	err := follow(ninth, `{}`, events)
	stop()
	if codeOf(err) != errcode.StreamLimit {
		t.Fatalf("ninth follower: err %v, want %s", err, errcode.StreamLimit)
	}

	// The reader goes away: the runtime cancels the stream's ctx, which
	// ends its journalctl and frees the slot.
	cancels[0]()
	select {
	case <-f.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("journalctl outlived its reader")
	}
	if err := <-done; err != nil {
		t.Errorf("a follower whose reader left returned %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancels = append(cancels, cancel)
	go func() { done <- follow(ctx, `{"lines":500}`, events) }()
	select {
	case <-f.started:
	case err := <-done:
		t.Fatalf("a follower after one left was refused: %v", err)
	}
	for _, c := range cancels {
		c()
	}
	for range 8 {
		if err := <-done; err != nil {
			t.Errorf("a follower whose reader left returned %v", err)
		}
	}

	// An emit that fails, as it does once the reader is gone, ends the
	// follow with its error.
	gone := errors.New("reader gone")
	err = run(context.Background(), env, json.RawMessage(`{}`), func(any) error { return gone })
	if !errors.Is(err, gone) {
		t.Errorf("follow after a failed emit: %v", err)
	}
	if err := follow(context.Background(), `{"lines":501}`, events); codeOf(err) != errcode.InvalidInput {
		t.Errorf("lines 501: err %v, want invalid_input", err)
	}
	// The runtime decodes a stream's query parameters by its schema.
	raw, err := schema.ParamsJSON(m.Streams()[0].ParamsType, url.Values{"unit": {"cron.service"}, "priority": {"3"}, "since": {"1764000000"}, "substring": {"x"}, "lines": {"20"}})
	if err != nil || string(raw) != `{"lines":20,"priority":3,"since":1764000000,"substring":"x","unit":"cron.service"}` {
		t.Errorf("parameters decode to %s, %v", raw, err)
	}
}

// TestJournalFollowStart: a follow with a start time gives the last entries,
// oldest first, and then goes on after the newest of them. journalctl before
// systemd 254 counts --lines from the start time when it follows, so the last
// entries are a read of their own.
func TestJournalFollowStart(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before        int
		params        string
		want          []string
		first, second []string // of journalctl's arguments
	}{
		{"lines", 4, `{"lines":2,"since":1764000000}`, []string{"3", "4", "live", "live too"},
			[]string{"--lines=2", "--reverse", "--since=@1764000000"}, []string{"--follow", "--no-tail", "--after-cursor=" + entry(4, "")["__CURSOR"].(string)}},
		{"no entry yet", 0, `{}`, []string{"live", "live too"}, []string{"--lines=100", "--reverse"}, []string{"--follow", "--no-tail", "--since=@"}},
		{"no match yet", 0, `{"substring":"live"}`, []string{"live", "live too"}, []string{"--grep="}, []string{"--grep=", "--follow", "--since=@"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeJournal{grep: true, later: []map[string]any{entry(8, "live"), entry(8, "live too")}, started: make(chan struct{}, 1), ended: make(chan struct{}, 1)}
			for i := tc.before; i > 0; i-- {
				f.entries = append(f.entries, entry(i, strconv.Itoa(i)))
			}
			m, _ := journalRig(f)
			got, err := followAll(t, m, f, journalAdmin, tc.params)
			if err != nil {
				t.Fatal(err)
			}
			var msgs []string
			for _, e := range got {
				msgs = append(msgs, e.Message)
			}
			if !slices.Equal(msgs, tc.want) {
				t.Errorf("followed %q, want %q", msgs, tc.want)
			}
			for i, want := range [][]string{tc.first, tc.second} {
				for _, w := range want {
					if !slices.ContainsFunc(f.streams[i], func(a string) bool { return strings.HasPrefix(a, w) }) {
						t.Errorf("journalctl run %d: %v lacks %s", i, f.streams[i], w)
					}
				}
			}
		})
	}
	f := &fakeJournal{entries: []map[string]any{entry(-1, "x")}}
	m, env := journalRig(f)
	gone := errors.New("reader gone")
	if err := m.Streams()[0].Run(context.Background(), env, json.RawMessage(`{}`), func(any) error { return gone }); !errors.Is(err, gone) || len(f.streams) != 1 {
		t.Errorf("a follow whose first entry finds no reader: %v after %d runs", err, len(f.streams))
	}
}

// followAll follows with params as p until the fake printed its entries,
// then ends the follow and returns what it emitted.
func followAll(t *testing.T, m module, f *fakeJournal, p core.Principal, params string) ([]Entry, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var (
		mu  sync.Mutex
		got []Entry
	)
	done := make(chan error, 1)
	go func() {
		done <- m.Streams()[0].Run(ctx, core.Env{Exec: f, Principal: p}, json.RawMessage(params), func(e any) error {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, e.(Entry))
			return nil
		})
	}()
	select {
	case <-f.started:
	case err := <-done:
		return nil, err
	case <-time.After(5 * time.Second):
		t.Fatal("the follow did not start")
	}
	cancel()
	<-f.ended
	if err := <-done; err != nil {
		t.Fatalf("follow %s: %v", params, err)
	}
	mu.Lock()
	defer mu.Unlock()
	return got, nil
}

func entryUnits(es []Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Unit)
	}
	return out
}

func TestOwnUnitsNeedAdmin(t *testing.T) {
	own := append(slices.Clone(OwnUnits), "darkpanel-task-01ABC-apply-1.service", "darkpanel-update-01ABC.service", "darkpanel-rollback-01ABC.service")
	f := &fakeJournal{entries: []map[string]any{unitEntry(1, "darkpanel-agent.service", "hello")},
		started: make(chan struct{}, 64), ended: make(chan struct{}, 64)}
	m := module{journal: &journalState{}}
	refused := func(what string, err error) {
		t.Helper()
		if e := errcode.From(err); err == nil || e.Code != errcode.Forbidden || e.Detail != "the Darkpanel service logs need admin scope" {
			t.Errorf("%s: %v; want auth.forbidden, the Darkpanel service logs need admin scope", what, err)
		}
	}
	for _, unit := range own {
		for _, p := range []core.Principal{journalReader, journalOperator} {
			_, err := queryHandler{m: m}.Read(context.Background(), core.Env{Exec: f, Principal: p}, JournalQuery{Unit: unit})
			refused("query "+unit+" as "+p.Actor, err)
			_, err = followAll(t, m, f, p, `{"unit":"`+unit+`"}`)
			refused("follow "+unit+" as "+p.Actor, err)
		}
		for _, p := range []core.Principal{journalAdmin, journalHostAdmin} {
			if _, err := (queryHandler{m: m}).Read(context.Background(), core.Env{Exec: f, Principal: p}, JournalQuery{Unit: unit}); err != nil {
				t.Errorf("query %s as %s: %v", unit, p.Actor, err)
			}
			if _, err := followAll(t, m, f, p, `{"unit":"`+unit+`"}`); err != nil {
				t.Errorf("follow %s as %s: %v", unit, p.Actor, err)
			}
		}
	}
	// A job's output belongs to its author, not to the daemon.
	job := "darkpanel-job-backup.service"
	if _, err := (queryHandler{m: m}).Read(context.Background(), core.Env{Exec: f, Principal: journalReader}, JournalQuery{Unit: job}); err != nil {
		t.Errorf("query %s at read scope: %v", job, err)
	}
	if _, err := followAll(t, m, f, journalReader, `{"unit":"`+job+`"}`); err != nil {
		t.Errorf("follow %s at read scope: %v", job, err)
	}
	for _, name := range []string{"darkpanel-task-.socket", "darkpanel-agent.socket", "darkpanel-taskx.service", "my-darkpanel-agent.service", "darkpanel-update-deadline-01ABC.timer", "darkpanel-updater.service"} {
		if isOwnUnit(name) {
			t.Errorf("isOwnUnit(%q) = true", name)
		}
	}
}

func TestUnfilteredDropsOwnUnits(t *testing.T) {
	m := module{journal: &journalState{}}
	read := func(p core.Principal, in JournalQuery, f *fakeJournal) JournalPage {
		t.Helper()
		page, err := queryHandler{m: m}.Read(context.Background(), core.Env{Exec: f, Principal: p}, in)
		if err != nil {
			t.Fatalf("query %+v as %s: %v", in, p.Actor, err)
		}
		return page
	}
	two := &fakeJournal{entries: []map[string]any{
		unitEntry(1, "darkpanel-agent.service", "agent"), unitEntry(2, "ssh.service", "ssh"),
	}}
	page := read(journalReader, JournalQuery{}, two)
	if got := entryUnits(page.Entries); !slices.Equal(got, []string{"ssh.service"}) || page.More || page.Cursor != "" {
		t.Errorf("unfiltered at read scope: %v, more %v, cursor %q; want [ssh.service], false, none", got, page.More, page.Cursor)
	}
	// A slice's journal holds its services' entries, Darkpanel's included.
	page = read(journalReader, JournalQuery{Unit: "system.slice"}, two)
	if got := entryUnits(page.Entries); !slices.Equal(got, []string{"ssh.service"}) {
		t.Errorf("system.slice at read scope: %v; want [ssh.service]", got)
	}
	for _, p := range []core.Principal{journalAdmin, journalHostAdmin} {
		if got := entryUnits(read(p, JournalQuery{}, two).Entries); !slices.Equal(got, []string{"darkpanel-agent.service", "ssh.service"}) {
			t.Errorf("unfiltered as %s: %v; want both", p.Actor, got)
		}
	}

	t.Run("the page counts only the entries it shows", func(t *testing.T) {
		f := &fakeJournal{}
		for i := range journalPageEntries {
			f.entries = append(f.entries, unitEntry(2*i, "ssh.service", "ssh"), unitEntry(2*i+1, "darkpanel-agent.service", "agent"))
		}
		f.entries = append(f.entries, unitEntry(2*journalPageEntries, "ssh.service", "one more"))
		page := read(journalReader, JournalQuery{}, f)
		if len(page.Entries) != journalPageEntries || !page.More || page.Cursor != f.entries[2*journalPageEntries-1]["__CURSOR"] {
			t.Fatalf("page: %d entries, more %v, cursor %q; want %d, true, the cursor of the last entry read (the agent's)",
				len(page.Entries), page.More, page.Cursor, journalPageEntries)
		}
		if slices.Contains(entryUnits(page.Entries), "darkpanel-agent.service") {
			t.Error("the page shows the agent's entries")
		}
		if args := f.lastStream(); slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--lines=") }) {
			t.Errorf("journalctl %v limits the lines it prints, which counts the entries the page drops", args)
		}
	})

	t.Run("follow", func(t *testing.T) {
		f := &fakeJournal{entries: two.entries, started: make(chan struct{}, 4), ended: make(chan struct{}, 4)}
		got, err := followAll(t, m, f, journalReader, `{}`)
		if err != nil || !slices.Equal(entryUnits(got), []string{"ssh.service"}) {
			t.Errorf("follow at read scope: %v, %v; want [ssh.service]", entryUnits(got), err)
		}
		got, err = followAll(t, m, f, journalAdmin, `{}`)
		if err != nil || !slices.Equal(entryUnits(got), []string{"ssh.service", "darkpanel-agent.service"}) {
			t.Errorf("follow as an admin: %v, %v; want both", entryUnits(got), err)
		}
	})
}

func codeOf(err error) errcode.Code {
	if err == nil {
		return ""
	}
	return errcode.From(err).Code
}
