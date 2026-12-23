package records

import (
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestName(t *testing.T) {
	label, long := strings.Repeat("a", 63), strings.Repeat("a.", 126)+"b"
	for typed, want := range map[string]string{
		"www.example.com":                 "www.example.com",
		"WWW.Example.COM.":                "www.example.com",
		"*.Example.com":                   "*.example.com",
		"_dmarc.example.com":              "_dmarc.example.com",
		"k1._domainkey.example.com":       "k1._domainkey.example.com",
		"xn--bcher-kva.example.com":       "xn--bcher-kva.example.com",
		label + ".example.com":            label + ".example.com",
		long:                              long,
		long + ".":                        long,
		"_sip._tcp.example.com":           "_sip._tcp.example.com",
		"-a-.example.com":                 "-a-.example.com",
		"*":                               "*",
		"example.com":                     "example.com",
		"*.sub.example.com":               "*.sub.example.com",
		"ns1.0-127.2.0.192.in-addr.arpa.": "ns1.0-127.2.0.192.in-addr.arpa",
	} {
		if got, err := ParseName("/name", typed); err != nil || got != want {
			t.Errorf("ParseName(%q) = %q, %v; want %q", typed, got, err, want)
		}
	}
	const letters = "the name holds only the letters a to z, digits, hyphens, underscores and dots, and * as its first label"
	for name, tc := range map[string]struct{ typed, text string }{
		"nothing":                   {"", "the name is required"},
		"a label of 64 characters":  {label + "a.example.com", "each label of the name is 1 to 63 characters"},
		"an empty label":            {"a..example.com", "each label of the name is 1 to 63 characters"},
		"a dot only":                {".", "each label of the name is 1 to 63 characters"},
		"a leading dot":             {".example.com", "each label of the name is 1 to 63 characters"},
		"254 characters":            {long + "c", "the name is at most 253 characters"},
		"a space":                   {"a b.example.com", letters},
		"* inside":                  {"sub.*.example.com", letters},
		"* in a label":              {"a*.example.com", letters},
		"* before letters":          {"*a.example.com", letters},
		"a letter that is no ASCII": {"bücher.example.com", letters},
		"a sign that folds to k":    {"\u212a.example.com", letters},
		"a quote":                   {`"a".example.com`, letters},
	} {
		got, err := ParseName("/name", tc.typed)
		if got != "" {
			t.Errorf("%s: a refused name gives %q", name, got)
		}
		refusedAt(t, name, err, "/name", tc.text)
	}
	_, err := ParseName("/newName", "a b")
	refusedAt(t, "the new name of an edit", err, "/newName", letters)
}

// TestFoldName: a name Cloudflare holds is compared without case and final
// dot, whatever else it is.
func TestFoldName(t *testing.T) {
	for name, want := range map[string]string{
		"WWW.Example.com.": "www.example.com", "sub.*.Example.com": "sub.*.example.com", ".": ".", "": "", "a..": "a.",
	} {
		if got := FoldName(name); got != want {
			t.Errorf("FoldName(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestDomainName: an international domain is named as its records are.
func TestDomainName(t *testing.T) {
	long := strings.Repeat("ü", 64) + ".example" // no domain
	for name, want := range map[string]string{
		long:                    long,
		"Example.COM.":          "example.com",
		"bücher.example":        "xn--bcher-kva.example",
		"BÜCHER.Example.":       "xn--bcher-kva.example",
		"xn--bcher-kva.example": "xn--bcher-kva.example",
		"ü.example":             "xn--tda.example",
		"faß.example":           "xn--fa-hia.example",
		"例え.テスト":                "xn--r8jz45g.xn--zckzah",
		// Samples of RFC 3492, section 7.1.
		"почемужеонинеговорятпорусски.example": "xn--b1abfaaepdrnnbgefbadotcwatmq2g4l.example",
		"3年b組金八先生.example":                     "xn--3b-ww4c5e180e575a65lsy2b.example",
		"安室奈美恵-with-super-monkeys.example":     "xn---with-super-monkeys-pc58ag80a8qai00g7n9n.example",
	} {
		if got := DomainName(name); got != want {
			t.Errorf("DomainName(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestDomainNameAsNetHTTP: the HTTP client of the standard library writes the host of a request in Punycode as well.
func TestDomainNameAsNetHTTP(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: a fixed seed makes the cases reproducible
	letters := []rune("abz019-äöüßñçżőαωжя中文字あんカ한글ไ𐍈𠀋")
	for range 2000 {
		label := []rune{letters[r.IntN(3)]}
		for range r.IntN(63) {
			label = append(label, letters[r.IntN(len(letters))])
		}
		name := string(label) + ".example"
		req := http.Request{Method: http.MethodGet, URL: &url.URL{Scheme: "http", Host: name, Path: "/"}}
		var b strings.Builder
		if err := req.Write(&b); err != nil {
			t.Fatal(err)
		}
		if got := DomainName(name); !strings.Contains(b.String(), "Host: "+got+"\r\n") {
			t.Fatalf("DomainName(%q) = %q, and the HTTP client writes\n%s", name, got, b.String())
		}
	}
}

func TestHost(t *testing.T) {
	for typed, want := range map[string]string{
		"Mail.Example.net.": "mail.example.net", "localhost": "localhost", "_dc-mx.1a2b.example.com": "_dc-mx.1a2b.example.com", "1.2.3": "1.2.3",
	} {
		if got, err := ParseHost("/content", typed); err != nil || got != want {
			t.Errorf("ParseHost(%q) = %q, %v; want %q", typed, got, err, want)
		}
	}
	for typed, text := range map[string]string{
		"":                              "the host name is required",
		".":                             "each label of the host name is 1 to 63 characters",
		"203.0.113.10":                  "a host name is expected here, not an address",
		"203.0.113.10.":                 "a host name is expected here, not an address",
		"2001:db8::1":                   "a host name is expected here, not an address",
		"*.example.com":                 "the host name holds only the letters a to z, digits, hyphens, underscores and dots",
		"https://a.example":             "the host name holds only the letters a to z, digits, hyphens, underscores and dots",
		strings.Repeat("a.", 127) + "a": "the host name is at most 253 characters",
	} {
		_, err := ParseHost("/target", typed)
		refusedAt(t, typed, err, "/target", text)
	}
}

func TestAddress(t *testing.T) {
	for typed, kind := range map[string]string{"203.0.113.10": "A", "2001:DB8:0:0:0:0:0:1": "AAAA"} {
		want := map[string]string{"A": "203.0.113.10", "AAAA": "2001:db8::1"}[kind]
		if got, err := ParseAddress(kind, typed); err != nil || got != want {
			t.Errorf("ParseAddress(%s, %q) = %q, %v; want %q", kind, typed, got, err, want)
		}
	}
	for _, tc := range [][2]string{{"A", "2001:db8::1"}, {"A", "203.0.113"}, {"A", "203.0.113.010"}, {"A", ""}, {"A", "example.com"}} {
		_, err := ParseAddress(tc[0], tc[1])
		refusedAt(t, tc[1], err, "/content", "an A record holds an IPv4 address")
	}
	for _, typed := range []string{"203.0.113.10", "fe80::1%eth0", "", "[2001:db8::1]", "2001:db8::1/64"} {
		_, err := ParseAddress("AAAA", typed)
		refusedAt(t, typed, err, "/content", "an AAAA record holds an IPv6 address")
	}
}

// FuzzParseName feeds an arbitrary name to ParseName. A name that is taken
// is its own normal form, folds like any name, and keeps DNS's limits.
func FuzzParseName(f *testing.F) {
	for _, s := range []string{"www.example.com", "*.Example.com.", "a*.b", "sub.*.b", "_dmarc.a", "a..b", ".", "", "bücher.a", "\u212a.a", strings.Repeat("a", 64)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		name, err := ParseName("/name", s)
		if err != nil {
			return
		}
		if again, err := ParseName("/name", name); err != nil || again != name || FoldName(s) != name {
			t.Fatalf("%q is taken as %q, which is taken as %q (%v); it folds to %q", s, name, again, err, FoldName(s))
		}
		if len(name) == 0 || len(name) > 253 || strings.Contains(strings.TrimPrefix(name, "*"), "*") {
			t.Fatalf("%q is taken as %q", s, name)
		}
		for _, l := range strings.Split(name, ".") {
			if len(l) < 1 || len(l) > 63 {
				t.Fatalf("%q is taken with the label %q", s, l)
			}
		}
	})
}
