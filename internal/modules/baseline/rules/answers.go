package rules

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
)

// Answers are what the reads of one check of a host answered.
type Answers struct {
	Facts       facts.Facts
	Exposure    Read[firewall.ExposureView] // firewall.exposure
	Updates     Read[Updates]               // system.updates
	AutoUpdates Read[AutoUpdates]           // system.autoupdates
	Reboot      Read[Reboot]                // system.reboot
	Fail2ban    Read[Fail2ban]              // fail2ban.status.get
}

// Read is the answer of one read, or why there is none.
type Read[T any] struct {
	Answer *T
	Err    error
}

// Answer decodes what a read gave.
func Answer[T any](raw json.RawMessage, err error) Read[T] {
	if err != nil {
		return Read[T]{Err: err}
	}
	out := new(T)
	if err := json.Unmarshal(raw, out); err != nil {
		return Read[T]{Err: formless(err)}
	}
	return Read[T]{Answer: out}
}

func formless(err error) error {
	return errcode.Wrap(errcode.Internal, err, "its answer has an unknown form")
}

// Updates is what the rules use of system.updates.
type Updates struct {
	Upgradable        []Upgradable `json:"upgradable"`
	HeldBack          []Held       `json:"heldBack"`
	RefreshedAt       *string      `json:"refreshedAt"`
	SecurityArchiveAt *string      `json:"securityArchiveAt"` // "": apt holds lists, but not that one
	FailedSources     []string     `json:"failedSources"`
	DpkgInterrupted   bool         `json:"dpkgInterrupted"`
}

// Upgradable is a package that a full upgrade installs or upgrades.
type Upgradable struct {
	Name     string `json:"name"`
	From     string `json:"from"` // "" for a package that is not installed yet
	Origin   string `json:"origin"`
	Security bool   `json:"security"`
}

// Held is an installed package that a full upgrade leaves alone.
type Held struct {
	Name     string `json:"name"`
	Origin   string `json:"origin"`
	Reason   string `json:"reason"` // held, phased or blocked
	Security bool   `json:"security"`
}

// AutoUpdates is what the rules use of system.autoupdates.
type AutoUpdates struct {
	Installed    bool    `json:"installed"`
	Enabled      bool    `json:"enabled"`
	Timers       bool    `json:"timers"`
	IntervalDays int     `json:"intervalDays"`
	LastRunAt    *string `json:"lastRunAt"`
	SetAt        *string `json:"setAt"`
}

// Reboot is what the rules use of system.reboot.
type Reboot struct {
	Required bool     `json:"required"`
	Packages []string `json:"packages"`
	Kernel   *Kernel  `json:"kernel"`
}

// Kernel is the version of the running kernel and of the newest installed one.
type Kernel struct {
	Running string `json:"running"`
	Newest  string `json:"newest"`
}

// Fail2ban is what the rules use of fail2ban.status.get.
type Fail2ban struct {
	Installed bool   `json:"installed"`
	Jails     []Jail `json:"jails"`
	CrowdSec  bool   `json:"crowdsec"`
}

// Jail is a running jail.
type Jail struct {
	Name string `json:"name"`
}

// DecodeFacts reads the answer of baseline.host.facts. A part whose key is
// absent is one that an older agent does not know: Failed names it with the
// others that could not be read.
func DecodeFacts(raw json.RawMessage) (facts.Facts, error) {
	if len(raw) > facts.MaxBytes {
		return facts.Facts{}, errcode.New(errcode.TooLarge, "the facts take more than 1 MiB")
	}
	var f facts.Facts
	var keys map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(raw, &f), json.Unmarshal(raw, &keys)); err != nil {
		return facts.Facts{}, formless(err)
	}
	for _, part := range facts.Parts() {
		if _, ok := keys[part]; !ok {
			f.Failed = append(f.Failed, facts.Gap{Part: part, Reason: tooOld})
		}
	}
	return f, nil
}

// The limits of a text that an agent sent, in characters, and of the lists
// for which facts has none.
const (
	maxText    = 255
	maxSetting = 4096 // sshd prints its algorithms on one line
	maxValues  = 100  // of one of sshd's settings, and of other lists that are short by nature
	maxGroups  = 200  // of one account
	maxRows    = 5000 // of any other list
)

// Clean holds a to the limits an agent keeps by itself, because a host that
// somebody broke into need not: it cuts each list and each text, and replaces
// the characters that could break a line or turn its direction.
func Clean(a *Answers) {
	f := &a.Facts
	f.Failed, f.Cut = first(f.Failed, len(facts.Parts())), first(f.Cut, len(facts.Parts()))
	for i := range f.Failed {
		f.Failed[i].Reason = oneLine(f.Failed[i].Reason)
	}
	f.Accounts = cut(f, facts.PartAccounts, f.Accounts, facts.MaxAccounts)
	for i := range f.Accounts {
		f.Accounts[i].Groups = cut(f, facts.PartAccounts, f.Accounts[i].Groups, maxGroups)
	}
	f.Sudo = cut(f, facts.PartSudo, f.Sudo, maxRows)
	left := maxRows // every rule is held against every account
	for i := range f.Sudo {
		f.Sudo[i].Who = cut(f, facts.PartSudo, f.Sudo[i].Who, left)
		left -= len(f.Sudo[i].Who)
	}
	f.Packages = cut(f, facts.PartPackages, f.Packages, maxRows)
	f.Listeners = cut(f, facts.PartListeners, f.Listeners, facts.MaxListeners)
	f.Files = cut(f, facts.PartFiles, f.Files, facts.MaxFiles)
	f.Secrets = cut(f, facts.PartSecrets, f.Secrets, facts.MaxFiles)
	f.Sysctls = cut(f, facts.PartSysctls, f.Sysctls, maxRows)
	if k := f.Keys; k != nil {
		k.Keys = cut(f, facts.PartKeys, k.Keys, facts.MaxKeys)
		k.Unread = cut(f, facts.PartKeys, k.Unread, facts.MaxAccounts)
	}
	if s := f.Apt; s != nil {
		s.Unsigned = cut(f, facts.PartApt, s.Unsigned, maxRows)
		s.Settings = cut(f, facts.PartApt, s.Settings, maxRows)
	}
	if s := f.Setuid; s != nil {
		s.Files = cut(f, facts.PartSetuid, s.Files, facts.MaxSetuid)
		s.Unfinished = cut(f, facts.PartSetuid, s.Unfinished, maxValues)
	}
	if d := f.Docker; d != nil {
		d.Warned = cut(f, facts.PartDocker, d.Warned, maxValues)
		d.Containers = cut(f, facts.PartDocker, d.Containers, facts.MaxContainers)
		for i := range d.Containers {
			d.Containers[i].Mounts = cut(f, facts.PartDocker, d.Containers[i].Mounts, facts.MaxMounts)
		}
	}
	var settings map[string][]string
	if s := f.SSH; s != nil {
		s.Passwords = cut(f, facts.PartSSH, s.Passwords, facts.MaxPasswords)
		s.Ports, s.HostKeys = first(s.Ports, maxValues), first(s.HostKeys, maxValues)
		s.Refused, s.Differs = oneLine(s.Refused), oneLine(s.Differs)
		settings, s.Settings = s.Settings, nil
	}
	clean(reflect.ValueOf(a).Elem())
	if settings != nil {
		f.SSH.Settings = map[string][]string{}
		for keyword, values := range settings {
			for _, v := range first(values, maxValues) {
				keyword := cleanText(keyword, maxText)
				f.SSH.Settings[keyword] = append(f.SSH.Settings[keyword], cleanText(v, maxSetting))
			}
		}
	}
}

func first[T any](list []T, n int) []T { return list[:min(n, len(list))] }

// cut is the first n of list, and names its part as cut when more were there.
func cut[T any](f *facts.Facts, part string, list []T, n int) []T {
	if len(list) > n && !slices.Contains(f.Cut, part) {
		f.Cut = append(f.Cut, part)
	}
	return first(list, n)
}

// clean cleans every text in v and cuts every list. The addresses and errors
// of the answers keep theirs in fields that cannot be set, and no rule prints
// them.
func clean(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		if v.CanSet() {
			v.SetString(cleanText(v.String(), maxText))
		}
	case reflect.Pointer:
		clean(v.Elem())
	case reflect.Struct:
		for i := range v.NumField() {
			clean(v.Field(i))
		}
	case reflect.Slice:
		if v.Len() > maxRows && v.CanSet() {
			v.SetLen(maxRows)
		}
		for i := range v.Len() {
			clean(v.Index(i))
		}
	}
}

// cleanText replaces what no name holds for a reader, control characters and
// those that change the direction of a text or cannot be seen, and cuts s to n
// characters. Neither mark is ASCII, so a name that was changed can be told.
func cleanText(s string, n int) string {
	return shorten(strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return utf8.RuneError
		}
		return r
	}, s), n)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Why something could not be read, for every kind of failure that has words of
// its own.
const (
	tooOld  = "This host's agent is too old for this check. Update it."
	tooLong = "The host answered with more than a check takes."
	offline = "The host is offline."
)

// tab is the name of a module's pages.
func tab(module string) string {
	switch module {
	case "baseline":
		return "Security"
	case "fail2ban":
		return "Intrusion prevention"
	case "users":
		return "Users and SSH"
	}
	return strings.ToUpper(module[:1]) + module[1:]
}

// off says that a module is turned off.
func off(module string) string { return "The " + tab(module) + " module is turned off on this host." }

// Reason says why a read of a module failed, as the report shows it.
func Reason(module string, err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return facts.ReasonLate
	}
	e := errcode.From(err)
	switch e.Code {
	case errcode.DeadlineExceeded:
		return facts.ReasonLate
	case errcode.HostOffline:
		return offline
	case errcode.TooLarge:
		return tooLong
	case errcode.ActionUnknown, errcode.HostVersionUnsupported:
		return tooOld
	case errcode.ModuleUnavailable:
		// "module fail2ban is unavailable on host h1: disabled"
		_, why, ok := strings.Cut(e.Detail, ": ")
		if !ok {
			why = e.Detail
		}
		switch why {
		case "disabled", "it is disabled on this host":
			return off(module)
		case coreactions.ReasonNotReported:
			return tooOld
		}
		return fmt.Sprintf("%s is unavailable on this host: %s", tab(module), quoted(why))
	}
	if e.Code.AdminDetail() {
		return unread(e.Code.Title())
	}
	return unread(cmp.Or(e.Detail, e.Code.Title()))
}

// unreadable begins what unread says in the host's own words.
const unreadable = "The host could not read this: "

// unread says that the host could not read something, in its own words.
func unread(words string) string {
	switch words {
	case facts.ReasonLate, tooOld:
		return words
	case "":
		return "The host could not read this."
	}
	return unreadable + quoted(words)
}

// quoted is the end of a sentence that gives somebody else's words.
func quoted(words string) string {
	return strings.TrimSuffix(shorten(cleanText(oneLine(words), maxSetting), 200), ".") + "."
}
