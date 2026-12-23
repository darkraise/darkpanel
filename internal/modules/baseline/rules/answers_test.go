package rules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/fail2ban"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/modules/system"
)

func encode(t testing.TB, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fill gives every field of v a value other than its zero one, and lists one
// element.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("text")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint16:
		v.SetUint(7)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0))
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Field(i); f.CanSet() {
				fill(f)
			}
		}
	}
}

// decodes sends an answer of a module, with every field set, through JSON to
// the type the rules read it with, and holds each of its fields to that of
// the module.
func decodes[Theirs, Ours any](t *testing.T) {
	t.Helper()
	var theirs Theirs
	fill(reflect.ValueOf(&theirs).Elem())
	sent := encode(t, theirs)
	got := Answer[Ours](sent, nil)
	if got.Err != nil {
		t.Fatal(got.Err)
	}
	var want, have map[string]any
	if err := errors.Join(json.Unmarshal(sent, &want), json.Unmarshal(encode(t, got.Answer), &have)); err != nil {
		t.Fatal(err)
	}
	within(t, reflect.TypeFor[Ours]().String(), want, have)
}

// within fails for a value of have that want does not have there.
func within(t *testing.T, at string, want, have any) {
	t.Helper()
	switch have := have.(type) {
	case map[string]any:
		w, _ := want.(map[string]any)
		for k, v := range have {
			within(t, at+"."+k, w[k], v)
		}
	case []any:
		w, _ := want.([]any)
		if len(w) != 1 || len(have) != 1 {
			t.Errorf("%s: %v, sent %v", at, have, want)
			return
		}
		within(t, at, w[0], have[0])
	default:
		if have != want {
			t.Errorf("%s: %v, sent %v", at, have, want)
		}
	}
}

func TestInputsMatchTheModules(t *testing.T) {
	decodes[system.Updates, Updates](t)
	decodes[system.AutoUpdates, AutoUpdates](t)
	decodes[system.RebootState, Reboot](t)
	decodes[fail2ban.Status, Fail2ban](t)

	// The firewall's answer is read with its own type. What matters there are
	// its words, and that a row comes back as it was sent.
	view := healthy(t).Exposure.Answer
	got := Answer[firewall.ExposureView](encode(t, view), nil)
	if got.Err != nil || !reflect.DeepEqual(got.Answer, view) {
		t.Errorf("the exposure came back as %+v, %v", got.Answer, got.Err)
	}
	f := healthy(t).Facts
	if got, err := DecodeFacts(encode(t, f)); err != nil || !reflect.DeepEqual(got, f) {
		t.Errorf("the facts came back as %+v, %v; want %+v", got, err, f)
	}

	// The words that a rule tells apart are those the modules say they answer.
	for _, c := range []struct {
		of    any
		field string
		words []string
	}{
		{exposure.Verdict{}, "Stranger", []string{reachOpen, reachInside, reachUnknown, "refused", "unreachable"}},
		{exposure.Verdict{}, "Origin", []string{"policy", "ufw", "ufw-framework", "darkpanel", "docker", "tailscale", "other"}},
		{firewall.ExposureView{}, "UFW", []string{"missing", "off", "not loaded", "on"}},
		{system.Held{}, "Reason", []string{"held", "phased", "blocked"}},
	} {
		field, _ := reflect.TypeOf(c.of).FieldByName(c.field)
		says := field.Tag.Get("jsonschema_description")
		for _, word := range c.words {
			if !regexp.MustCompile(`(^|[ :])` + word + `([ ,:.]|$)`).MatchString(says) {
				t.Errorf("%T.%s is never %q: %s", c.of, c.field, word, says)
			}
		}
	}
}

// What is asked of an agent stays within the limits of the read, whose schema
// refuses more.
func TestInput(t *testing.T) {
	in := Input(true)
	if !in.Exposure || Input(false).Exposure {
		t.Error("the exposure is asked for, or not, against what was said")
	}
	if len(in.Packages) == 0 || len(in.Packages) > facts.MaxPackages || len(in.Sysctls) == 0 || len(in.Sysctls) > facts.MaxSysctls {
		t.Errorf("%d packages and %d kernel keys, want at most %d and %d", len(in.Packages), len(in.Sysctls), facts.MaxPackages, facts.MaxSysctls)
	}
	for _, list := range [][]string{in.Packages, in.Sysctls} {
		if len(sorted(list)) != len(list) {
			t.Errorf("one name is asked for twice in %v", list)
		}
	}
	for _, name := range []string{"telnetd", "consul", "php-horde*", "chrony", "systemd-timesyncd"} {
		if !slices.Contains(in.Packages, name) {
			t.Errorf("%s is not asked for", name)
		}
	}
	// Every key that a rule looks at is asked for: without them all, nothing
	// else than their checks turns unknown, and with them none does.
	f := healthy(t)
	asked := map[string]bool{}
	for _, key := range in.Sysctls {
		asked[strings.ReplaceAll(key, ".", "/")] = true
	}
	f.Facts.Sysctls = slices.DeleteFunc(f.Facts.Sysctls, func(s facts.Sysctl) bool {
		key := s.Key
		if s.Interface != "" {
			key = strings.Replace(key, "/"+s.Interface+"/", "/*/", 1)
		}
		return !asked[key]
	})
	if got, want := outcomes(f), outcomes(healthy(t)); !maps.Equal(got, want) {
		t.Errorf("with the keys that are asked for alone: %v, want %v", got, want)
	}
}

// outcomes is what each check came to.
func outcomes(f *fixture) map[string]string {
	out := map[string]string{}
	for _, o := range f.judge().Outcomes {
		out[o.ID] = o.Outcome
	}
	return out
}

func TestReason(t *testing.T) {
	long := strings.Repeat("x", 300)
	for _, c := range []struct {
		module string
		err    error
		want   string
	}{
		{"fail2ban", errcode.New(errcode.ModuleUnavailable, "module fail2ban is unavailable on host h1: disabled"), "The Intrusion prevention module is turned off on this host."},
		{"users", errcode.New(errcode.ModuleUnavailable, "module users is unavailable on host h1: disabled"), "The Users and SSH module is turned off on this host."},
		{"baseline", errcode.New(errcode.ModuleUnavailable, "module baseline is unavailable on host h1: disabled"), "The Security module is turned off on this host."},
		{"firewall", errcode.New(errcode.ModuleUnavailable, "module firewall is unavailable on host h1: ufw is not installed"), "Firewall is unavailable on this host: ufw is not installed."},
		{"system", errcode.New(errcode.ModuleUnavailable, "module system is unavailable on host h1: not reported by the host yet"), oldAgent},
		{"system", errcode.New(errcode.ActionUnknown, "no action system.updates v1"), oldAgent},
		{"system", errcode.New(errcode.HostVersionUnsupported, "the agent speaks version 3"), oldAgent},
		{"system", errcode.New(errcode.HostOffline, "host h1 is not connected"), "The host is offline."},
		{"system", errcode.New(errcode.DeadlineExceeded, "system.updates did not finish within 60s"), late},
		{"system", fmt.Errorf("dispatch: %w", context.DeadlineExceeded), late},
		{"baseline", errcode.New(errcode.TooLarge, "the facts take more than 1 MiB"), "The host answered with more than a check takes."},
		{"system", errcode.New(errcode.Internal, "apt-cache failed:\n  E: no lists."), "The host could not read this: apt-cache failed: E: no lists."},
		{"system", errcode.New(errcode.Internal, long), "The host could not read this: " + long[:199] + "…."},
		{"system", errors.New("a cause that is for the log"), "The host could not read this: Internal error."},
	} {
		if got := Reason(c.module, c.err); got != c.want {
			t.Errorf("%s, %v: %q, want %q", c.module, c.err, got, c.want)
		}
	}
}

// A part that an older agent does not know is missing with that reason, and
// one that could not be read keeps its own.
func TestDecodeFacts(t *testing.T) {
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(encode(t, healthy(t).Facts), &sent); err != nil {
		t.Fatal(err)
	}
	delete(sent, facts.PartSetuid)
	sent["ssh"], sent["failed"] = json.RawMessage("null"), json.RawMessage(`[{"part":"ssh","reason":"no sshd"}]`)
	f := healthy(t)
	var err error
	if f.Facts, err = DecodeFacts(encode(t, sent)); err != nil {
		t.Fatal(err)
	}
	if got := f.outcome(t, "files.setuid-unowned"); got.Outcome != unsure || got.Reason != oldAgent {
		t.Errorf("an absent part: %s, %q", got.Outcome, got.Reason)
	}
	if got := f.outcome(t, "ssh.password"); got.Outcome != unsure || got.Reason != "The host could not read this: no sshd." {
		t.Errorf("a part that failed: %s, %q", got.Outcome, got.Reason)
	}
	for _, bad := range []string{"", "[]", "{", `{"os":7}`, `{"accounts":[{"uid":"x"}]}`} {
		if _, err := DecodeFacts(json.RawMessage(bad)); errcode.From(err).Code != errcode.Internal {
			t.Errorf("%q was taken for facts: %v", bad, err)
		}
	}
	for _, bad := range []string{"", "[]", "{", `{"upgradable":7}`} {
		if got := Answer[Updates](json.RawMessage(bad), nil); got.Answer != nil || errcode.From(got.Err).Code != errcode.Internal {
			t.Errorf("%q was taken for an answer: %v", bad, got.Err)
		}
	}
}

// The controller applies the limits of the read again, because a host that
// somebody broke into need not keep them. What it cuts is said.
func TestAHostileAnswerIsCut(t *testing.T) {
	f := healthy(t)
	in := &f.Facts
	in.Failed, in.Cut = nil, nil
	for i := range 1200 {
		in.Accounts = append(in.Accounts, facts.Account{Name: fmt.Sprintf("root%04d", i), UID: 0, Login: true, Password: "none", Scheme: "md5"})
		in.Files = append(in.Files, facts.File{Path: fmt.Sprintf("/etc/cron.d/%04d", i), Owner: "deploy", Group: "root", Mode: "0644"})
		in.Setuid.Files = append(in.Setuid.Files, facts.SetuidFile{Path: fmt.Sprintf("/tmp/%04d", i)})
		in.Packages = append(in.Packages, facts.Package{Name: fmt.Sprintf("php-horde-%04d", i), Version: "1"})
		in.Docker.Containers = append(in.Docker.Containers, facts.Container{Name: fmt.Sprintf("c%04d", i), Privileged: true})
	}
	in.OS.Version = "12"
	sent := encode(t, in)
	if len(sent) > facts.MaxBytes || len(sent) < facts.MaxBytes/3 {
		t.Fatalf("the facts take %d bytes, want them near 1 MiB", len(sent))
	}
	var err error
	if f.Facts, err = DecodeFacts(sent); err != nil {
		t.Fatal(err)
	}
	updates := Updates{SecurityArchiveAt: f.ago(1)}
	name := strings.Repeat("l", 60)
	for i := range 40_000 {
		updates.Upgradable = append(updates.Upgradable, Upgradable{Name: fmt.Sprintf("%s%05d", name, 40_000-i), From: "1", Origin: "Docker CE:x", Security: i%2 == 0})
	}
	if f.Updates = Answer[Updates](encode(t, updates), nil); f.Updates.Err != nil {
		t.Fatal(f.Updates.Err)
	}

	Clean(&f.Answers)
	got := f.judge()
	sound(t, got)
	for id, want := range map[string]struct {
		found  int
		reason string
		more   report.Severities
	}{
		"accounts.uid0":            {495, moreAccounts, report.Severities{Critical: 445}},
		"files.root-runs-writable": {200, moreFiles, report.Severities{High: 150}},
		"files.setuid-unowned":     {498, "The host has more than 500 such files; the rest was not looked at.", report.Severities{High: 448}},
		"packages.unsupported":     {1200, "", report.Severities{Medium: 1150}},
		"docker.privileged":        {299, moreContainers, report.Severities{High: 249}},
	} {
		o := got.Outcomes[slices.IndexFunc(got.Outcomes, func(o Outcome) bool { return o.ID == id })]
		if len(o.Findings) != report.MaxFindings || o.More == nil || *o.More != want.more || o.Reason != want.reason {
			t.Errorf("%s: %d findings, %+v more, %q; want %d, %+v, %q", id, len(o.Findings), o.More, o.Reason, report.MaxFindings, want.more, want.reason)
		}
	}
	if len(got.Updates) != maxUpdates || !got.UpdatesRead {
		t.Errorf("%d waiting updates are kept, want %d", len(got.Updates), maxUpdates)
	}
	if _, err := DecodeFacts(encode(t, strings.Repeat("x", facts.MaxBytes))); errcode.From(err).Code != errcode.TooLarge {
		t.Errorf("facts above 1 MiB: %v, want %s", err, errcode.TooLarge)
	}
}

// Every list and every text of an answer has a limit, whatever its field, and
// none keeps a character that breaks a line or turns its direction.
func TestClean(t *testing.T) {
	a := healthy(t).Answers
	a.Facts.Exposure = healthy(t).Exposure.Answer
	fill(reflect.ValueOf(&a.Updates.Answer).Elem())
	fill(reflect.ValueOf(&a.AutoUpdates.Answer).Elem())
	fill(reflect.ValueOf(&a.Reboot.Answer).Elem())
	fill(reflect.ValueOf(&a.Fail2ban.Answer).Elem())
	const lines = "a\nb\x00c\u202ed\u200be\u2028f"
	hostile(reflect.ValueOf(&a).Elem(), lines+strings.Repeat("é", 600), 6000)
	a.Facts.SSH.Settings = map[string][]string{lines: slices.Repeat([]string{lines + strings.Repeat("x", 5000)}, 200)}
	a.Facts.Accounts[0].Groups = slices.Repeat([]string{"g"}, 300)
	a.Facts.Docker.Containers[0].Mounts = slices.Repeat([]facts.Mount{{Source: "/"}}, 300)
	Clean(&a)
	if groups, mounts := len(a.Facts.Accounts[0].Groups), len(a.Facts.Docker.Containers[0].Mounts); groups != maxGroups || mounts != facts.MaxMounts {
		t.Errorf("%d groups of an account and %d mounts of a container, want %d and %d", groups, mounts, maxGroups, facts.MaxMounts)
	}

	var walk func(at string, v reflect.Value)
	walk = func(at string, v reflect.Value) {
		switch v.Kind() {
		case reflect.String:
			s := v.String()
			limit := maxText
			if strings.Contains(at, ".Settings") && !strings.HasSuffix(at, "key") {
				limit = maxSetting
			}
			if n := len([]rune(s)); n > limit {
				t.Errorf("%s holds %d characters", at, n)
			}
			if strings.ContainsAny(s, "\n\x00\u202e\u200b\u2028") {
				t.Errorf("%s holds a character that no name has: %q", at, s[:20])
			}
		case reflect.Pointer:
			if !v.IsNil() {
				walk(at, v.Elem())
			}
		case reflect.Struct:
			for i := range v.NumField() {
				if v.Type().Field(i).IsExported() {
					walk(at+"."+v.Type().Field(i).Name, v.Field(i))
				}
			}
		case reflect.Slice:
			if v.Len() > maxRows {
				t.Errorf("%s holds %d entries", at, v.Len())
			}
			if v.Len() > 0 {
				walk(at, v.Index(0))
			}
		case reflect.Map:
			for _, k := range v.MapKeys() {
				walk(at+" key", k)
				walk(at, v.MapIndex(k))
			}
		}
	}
	walk("answers", reflect.ValueOf(a))
	for part, n := range map[string]int{
		facts.PartAccounts: len(a.Facts.Accounts), facts.PartKeys: len(a.Facts.Keys.Keys), facts.PartListeners: len(a.Facts.Listeners), facts.PartFiles: len(a.Facts.Files),
		facts.PartSetuid: len(a.Facts.Setuid.Files), facts.PartDocker: len(a.Facts.Docker.Containers), facts.PartSSH: len(a.Facts.SSH.Passwords), facts.PartSudo: len(a.Facts.Sudo),
	} {
		if n > 500 && part != facts.PartSudo || !slices.Contains(a.Facts.Cut, part) {
			t.Errorf("%s holds %d entries; cut names %v", part, n, a.Facts.Cut)
		}
	}
}

// hostile makes every list in v long, and every text in its first entry s.
func hostile(v reflect.Value, s string, n int) {
	switch v.Kind() {
	case reflect.String:
		if v.CanSet() {
			v.SetString(s)
		}
	case reflect.Pointer:
		if !v.IsNil() {
			hostile(v.Elem(), s, n)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			hostile(v.Field(i), s, n)
		}
	case reflect.Slice:
		if !v.CanSet() {
			return
		}
		if v.Len() == 0 {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		}
		hostile(v.Index(0), s, 2)
		long := reflect.MakeSlice(v.Type(), n, n)
		long.Index(0).Set(v.Index(0))
		v.Set(long)
	}
}
