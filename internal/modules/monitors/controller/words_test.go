package controller

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

const webWordsFile = "../../../../web/src/modules/monitors/words.json"

// updateWords rewrites the file: go test -run '^TestWebWords$' ./internal/modules/monitors/controller -args -update
var updateWords = flag.Bool("update", false, "rewrite "+webWordsFile)

// webWords are the texts of the reads, with {name} for a monitor or a host, {n} for a number, {time} for a date and {span}
// for a length of time.
type webWords struct {
	Details      []string `json:"details"`      // of a monitor, its last check, its changes and a host that checks
	Titles       []string `json:"titles"`       // of alerts
	AlertDetails []string `json:"alertDetails"` // likewise
}

// TestWebWords: the tests and pictures of the web pages have monitors and alerts of their own making. The file says what
// the controller can say about one, and a test of the web holds them to it.
func TestWebWords(t *testing.T) {
	const name, n = "{name}", 7654321
	words := webWords{}
	say := func(to *[]string, text string) {
		text = strings.NewReplacer("7654321", "{n}", utc(0), "{time}").Replace(text)
		if text != "" && !slices.Contains(*to, text) {
			*to = append(*to, text)
		}
	}
	for number := 1; check.Reason(number) != ""; number++ {
		reason := check.Reason(number)
		for _, fault := range []string{"", check.Expired, check.NotYetValid, check.WrongName, check.SelfSigned, check.UnknownAuthority, check.IncompleteChain, check.ExpiredIntermediate} {
			for _, place := range []string{name, ""} {
				say(&words.Details, check.Sentence(reason, check.Words{Place: place, Status: n, TimeoutSeconds: n, Fault: fault}))
			}
			k := known{standing: standing{reason: number, detailStatus: n, detailFault: fault}}
			switch _, isCut := cutTexts[reason]; {
			case isCut:
				say(&words.AlertDetails, cutTexts[reason].detail)
				say(&words.Titles, title(alertCutOff, reason, name, true, 0))
			case check.Outcome(reason) == check.Failed:
				say(&words.AlertDetails, sentence(k.failure(), ""))
			default:
				say(&words.AlertDetails, sentence(cause(reason, name), name))
			}
		}
	}
	say(&words.Details, known{monitor: monitor{Definition: Definition{PlaceID: "h"}}}.firstCheck(name)) // while nothing runs
	running.Store(true)
	defer running.Store(false)
	for _, problem := range []string{"", check.PlaceOffline, check.PlaceRevoked, check.ModuleOff, check.AgentOld, check.AgentNew, check.PlaceFailed} {
		say(&words.Details, known{monitor: monitor{Definition: Definition{PlaceID: "h"}}, problem: problem}.firstCheck(name))
	}
	for _, firing := range []bool{true, false} {
		for _, a := range []struct {
			kind, level, name string
			left              int64
		}{
			{alertDown, "", name, 0}, {alertDown, check.Expired, name, 0}, {alertCertificate, levelEnded, name, 0}, {alertCertificate, levelCritical, name, hour},
			{alertCertificate, levelCritical, name, 5 * hour}, {alertCertificate, levelWarning, name, day}, {alertCertificate, levelWarning, name, n * day},
			{alertNoResult, "", name, 0}, {alertNoResult, "", "", 0},
		} {
			say(&words.Titles, strings.Replace(title(a.kind, a.level, a.name, firing, a.left), " 5 hours", " {n} hours", 1))
		}
	}
	say(&words.Titles, title(alertCutOff, "", name, false, 0))
	a := alert{alertRow: alertRow{state: alertFiring, since: 0}}
	a.resolve(n * day)
	say(&words.AlertDetails, strings.Replace(a.detail, span(n*day), "{span}", 1))
	say(&words.AlertDetails, "Valid until "+utc(0))

	got, err := json.MarshalIndent(words, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *updateWords {
		if err := os.WriteFile(webWordsFile, got, 0o644); err != nil { //nolint:gosec // G306: a file of the sources
			t.Fatal(err)
		}
	}
	if stored, err := os.ReadFile(webWordsFile); err != nil || !bytes.Equal(stored, got) {
		t.Error("web/src/modules/monitors/words.json is out of date; run go test -run '^TestWebWords$' ./internal/modules/monitors/controller -args -update")
	}
}
