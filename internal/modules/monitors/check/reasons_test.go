package check

import (
	"strings"
	"testing"
)

// The numbers are what the results of a day are stored with, so a line of this list never changes.
var numbers = map[string]int{
	NameUnknown: 1, DNSFailed: 2, AddressRefused: 3, ConnectionRefused: 4, Unreachable: 5, Timeout: 6,
	ConnectionClosed: 7, TLSFailed: 8, BadCertificate: 9, WrongStatus: 10, TextMissing: 11, BadAnswer: 12,
	RedirectRefused: 13, TooManyRedirects: 14,
	CannotPing: 15, NoTrustStore: 16, PlaceRefused: 17, NotSupported: 18, PlaceBusy: 19,
	PlaceOffline: 20, PlaceRevoked: 21, ModuleOff: 22, AgentOld: 23, AgentNew: 24, PlaceFailed: 25,
	CutPublic: 26, CutTailnet: 27, CutAll: 28, CutPublicNames: 29, CutTailnetNames: 30, CutNames: 31,
	PlaceGone: 32, Stopped: 33,
	CutAllIPv4: 34, CutAllIPv6: 35, CutPublicIPv4: 36, CutPublicIPv6: 37,
}

func TestReasons(t *testing.T) {
	seen := map[int]string{}
	for _, r := range reasons {
		if other := seen[r.number]; other != "" {
			t.Errorf("%s and %s share the number %d", other, r.name, r.number)
		}
		seen[r.number] = r.name
		if want, ok := numbers[r.name]; !ok || r.number != want {
			t.Errorf("%s has the number %d, want %d", r.name, r.number, want)
		}
		if Number(r.name) != r.number || Reason(r.number) != r.name {
			t.Errorf("%s: Number %d, Reason %q", r.name, Number(r.name), Reason(r.number))
		}
		for _, w := range []Words{{Place: "web-1", TimeoutSeconds: 7, Status: 503, Fault: Expired}, {}} {
			s := Sentence(r.name, w)
			if s == "" || strings.ContainsAny(s, "{}") || len(s) > 90 {
				t.Errorf("the sentence of %s with %+v is %q", r.name, w, s)
			}
		}
	}
	if len(seen) != len(numbers) {
		t.Errorf("%d reasons, want the %d of the list", len(seen), len(numbers))
	}
	if Number("") != 0 || Reason(0) != "" || Number("new") != 0 || Reason(1000) != "" || Sentence("", Words{}) != "" {
		t.Error("a reason this version does not know has a number, a name or a sentence")
	}
	if Outcome("") != OK || Outcome(Timeout) != Failed || Outcome(CannotPing) != Unmeasured || Outcome(PlaceBusy) != Skipped || Outcome(Stopped) != "" {
		t.Errorf("outcomes %q, %q, %q, %q, %q", Outcome(""), Outcome(Timeout), Outcome(CannotPing), Outcome(PlaceBusy), Outcome(Stopped))
	}
}

func TestSentence(t *testing.T) {
	w := Words{Place: "web-1", TimeoutSeconds: 10, Status: 503}
	for _, tt := range []struct{ reason, want string }{
		{Timeout, "no answer within 10 s"},
		{WrongStatus, "the server answered 503"},
		{PlaceOffline, "web-1 is offline"},
		{ModuleOff, "the monitors module is off on web-1"},
		{CutPublic, "web-1 reaches no address on the internet"},
		{BadCertificate, "the certificate cannot be verified"},
		{RedirectRefused, "a redirect leads from a public address to a private one or to the checking host's network"},
	} {
		if got := Sentence(tt.reason, w); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.reason, got, tt.want)
		}
	}
	if got, want := Sentence(PlaceOffline, Words{}), "the host it is checked from is offline"; got != want {
		t.Errorf("for a reader who may not see the place: %q, want %q", got, want)
	}
	if got, want := Sentence(CannotPing, Words{Place: "{status}", Status: 5}), "{status} may not send pings"; got != want {
		t.Errorf("a name is not read as a part of the sentence: %q, want %q", got, want)
	}
	for fault, want := range map[string]string{
		Expired:             "the certificate has expired",
		NotYetValid:         "the certificate is not valid yet",
		WrongName:           "the certificate is for another name",
		SelfSigned:          "the certificate is self-signed",
		UnknownAuthority:    "the certificate comes from an unknown authority",
		IncompleteChain:     "the certificate came without its intermediate certificate",
		ExpiredIntermediate: "the certificate rests on an expired intermediate certificate",
		InvalidChain:        "the certificate cannot be verified",
	} {
		if got := Sentence(BadCertificate, Words{Fault: fault}); got != want {
			t.Errorf("%s: %q, want %q", fault, got, want)
		}
	}
}
