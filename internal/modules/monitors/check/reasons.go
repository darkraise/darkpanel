package check

import (
	"strconv"
	"strings"
)

// The outcomes of a check.
const (
	OK         = "ok"
	Failed     = "failed"     // the target did not answer as it should
	Unmeasured = "unmeasured" // the host that checks could not measure, which says nothing about the target
	Skipped    = "skipped"    // the check did not run, or its times mean nothing
)

// The reasons why a check failed.
const (
	NameUnknown       = "name_unknown"
	DNSFailed         = "dns_failed"
	AddressRefused    = "address_refused"
	ConnectionRefused = "connection_refused"
	Unreachable       = "unreachable"
	Timeout           = "timeout"
	ConnectionClosed  = "connection_closed"
	TLSFailed         = "tls_failed"
	BadCertificate    = "certificate" // Result.Faults says what is wrong with it
	WrongStatus       = "status"
	TextMissing       = "text_missing"
	BadAnswer         = "bad_answer"
	RedirectRefused   = "redirect_refused"
	TooManyRedirects  = "too_many_redirects"
)

// The reasons why there is no result: the agent's own, then those the controller finds.
const (
	CannotPing   = "cannot_ping"
	NoTrustStore = "no_trust_store"
	PlaceRefused = "place_refused"
	NotSupported = "not_supported"
	PlaceBusy    = "place_busy"

	PlaceOffline = "place_offline"
	PlaceRevoked = "place_revoked"
	ModuleOff    = "module_off"
	AgentOld     = "agent_old"
	AgentNew     = "agent_new"
	PlaceFailed  = "place_failed"

	CutPublic       = "cut_public"
	CutTailnet      = "cut_tailnet"
	CutAll          = "cut_all"
	CutPublicNames  = "cut_public_names"
	CutTailnetNames = "cut_tailnet_names"
	CutNames        = "cut_names"

	// Of the addresses of one family only.
	CutAllIPv4    = CutAll + OfIPv4
	CutAllIPv6    = CutAll + OfIPv6
	CutPublicIPv4 = CutPublic + OfIPv4
	CutPublicIPv6 = CutPublic + OfIPv6
	OfIPv4        = "_ipv4"
	OfIPv6        = "_ipv6"

	PlaceGone = "place_gone"
	Stopped   = "stopped"
)

// The faults of a certificate.
const (
	Expired             = "expired"
	NotYetValid         = "not_yet_valid"
	WrongName           = "wrong_name"
	SelfSigned          = "self_signed"
	UnknownAuthority    = "unknown_authority"
	IncompleteChain     = "incomplete_chain"
	ExpiredIntermediate = "expired_intermediate"
	InvalidChain        = "invalid_chain"
)

var allFaults = [...]string{Expired, NotYetValid, WrongName, SelfSigned, UnknownAuthority, IncompleteChain, ExpiredIntermediate, InvalidChain}

// IsStrange reports whether a certificate with this fault can be that of another server than the one which was asked for.
func IsStrange(fault string) bool {
	return fault == WrongName || fault == SelfSigned || fault == UnknownAuthority
}

// IsEnd reports whether a certificate with this fault was valid until its end, or until that of its authority.
func IsEnd(fault string) bool { return fault == Expired || fault == ExpiredIntermediate }

// reasons holds each reason with the number that stored results keep for it, the outcome a check with it has ("" when
// no check ran) and its words. A number is never changed or used again; a new reason gets the next one.
var reasons = [...]struct {
	number               int
	name, outcome, words string
}{
	{1, NameUnknown, Failed, "the name does not exist"},
	{2, DNSFailed, Failed, "the name could not be looked up"},
	{3, AddressRefused, Failed, "the name leads to an address no monitor may check"},
	{4, ConnectionRefused, Failed, "the connection was refused"},
	{5, Unreachable, Failed, "the address cannot be reached"},
	{6, Timeout, Failed, "no answer within {timeout} s"},
	{7, ConnectionClosed, Failed, "the connection was closed without an answer"},
	{8, TLSFailed, Failed, "no secure connection could be made"},
	{9, BadCertificate, Failed, "the certificate {fault}"},
	{10, WrongStatus, Failed, "the server answered {status}"},
	{11, TextMissing, Failed, "the answer lacks the expected text"},
	{12, BadAnswer, Failed, "the answer is not valid HTTP"},
	{13, RedirectRefused, Failed, "a redirect leads from a public address to a private one or to the checking host's network"},
	{14, TooManyRedirects, Failed, "more than 5 redirects"},
	{15, CannotPing, Unmeasured, "{place} may not send pings"},
	{16, NoTrustStore, Unmeasured, "{place} has no list of trusted authorities"},
	{17, PlaceRefused, Unmeasured, "{place} itself refuses to open the connection"},
	{18, NotSupported, Unmeasured, "the agent of {place} does not know a setting of this monitor"},
	{19, PlaceBusy, Skipped, "{place} was too busy for the check, or its clock jumped"},
	{20, PlaceOffline, "", "{place} is offline"},
	{21, PlaceRevoked, "", "{place} was revoked"},
	{22, ModuleOff, "", "the monitors module is off on {place}"},
	{23, AgentOld, "", "the agent of {place} is too old to check"},
	{24, AgentNew, "", "the agent of {place} is newer than the controller"},
	{25, PlaceFailed, "", "{place} did not answer"},
	{26, CutPublic, "", "{place} reaches no address on the internet"},
	{27, CutTailnet, "", "{place} reaches nothing on its tailnet"},
	{28, CutAll, "", "{place} reaches none of the addresses it checks"},
	{29, CutPublicNames, "", "{place} cannot look up names"},
	{30, CutTailnetNames, "", "{place} cannot look up tailnet names"},
	{31, CutNames, "", "{place} cannot look up any name"},
	{32, PlaceGone, "", "the host it was checked from was deleted"},
	{33, Stopped, "", "the controller was not checking"},
	{34, CutAllIPv4, "", "{place} reaches none of the IPv4 addresses it checks"},
	{35, CutAllIPv6, "", "{place} reaches none of the IPv6 addresses it checks"},
	{36, CutPublicIPv4, "", "{place} reaches no IPv4 address on the internet"},
	{37, CutPublicIPv6, "", "{place} reaches no IPv6 address on the internet"},
}

// Number is the number of reason, or 0 for "" and for one this version does not know.
func Number(reason string) int {
	for _, r := range reasons {
		if r.name == reason {
			return r.number
		}
	}
	return 0
}

// Reason is the reason with that number, or "" for 0 and for one this version does not know.
func Reason(number int) string {
	for _, r := range reasons {
		if r.number == number {
			return r.name
		}
	}
	return ""
}

// Outcome is the outcome of a check that ended with reason, OK for "". It is "" for a reason no check ends with.
func Outcome(reason string) string {
	if reason == "" {
		return OK
	}
	for _, r := range reasons {
		if r.name == reason {
			return r.outcome
		}
	}
	return ""
}

// Words are what the sentence of a reason names besides the reason itself.
type Words struct {
	Place          string // the host that checks; "" for a reader who may not see it
	TimeoutSeconds int    // the monitor's, for Timeout
	Status         int    // of the answer, for WrongStatus
	Fault          string // the first fault of the certificate, for BadCertificate
}

// Sentence says in words why a check failed or why there is no result, without a capital or a full stop. It is ""
// for a reason this version does not know.
func Sentence(reason string, w Words) string {
	if w.Place == "" {
		w.Place = "the host it is checked from"
	}
	for _, r := range reasons {
		if r.name == reason {
			return strings.NewReplacer("{place}", w.Place, "{timeout}", strconv.Itoa(w.TimeoutSeconds),
				"{status}", strconv.Itoa(w.Status), "{fault}", faultWords(w.Fault)).Replace(r.words)
		}
	}
	return ""
}

// faultWords says what a fault means, after "the certificate".
func faultWords(fault string) string {
	switch fault {
	case Expired:
		return "has expired"
	case NotYetValid:
		return "is not valid yet"
	case WrongName:
		return "is for another name"
	case SelfSigned:
		return "is self-signed"
	case UnknownAuthority:
		return "comes from an unknown authority"
	case IncompleteChain:
		return "came without its intermediate certificate"
	case ExpiredIntermediate:
		return "rests on an expired intermediate certificate"
	}
	return "cannot be verified"
}
