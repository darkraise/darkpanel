package headscale

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// FuzzAPIKeyOutput: what the command prints is taken for a key only when it is one, whole.
func FuzzAPIKeyOutput(f *testing.F) {
	key := "hskey-api-exHNti6Fid18-" + strings.Repeat("aB3_", 16)
	for _, s := range []string{`"` + key + `"`, key, `"` + key + "a\"", `"` + key + `" "x"`, `["` + key + `"]`, `{}`, ``} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, out []byte) {
		key, prefix, ok := apiKeyOf(out)
		if ok != (key != "") || ok && (len(key) != 87 || !strings.HasPrefix(key, "hskey-api-"+prefix+"-") || strings.ContainsFunc(key, unicode.IsControl)) {
			t.Errorf("%q is read as the key %q with the prefix %q, %v", out, key, prefix, ok)
		}
	})
}

// FuzzLogLine: the end of a log is one short line.
func FuzzLogLine(f *testing.F) {
	for _, s := range []string{
		`{"level":"warn","time":1798033601,"message":"listening without TLS but ServerURL does not start with http://"}` + "\n",
		"Error: headscale ran into an error and had to shut down: initial DERPMap is empty\n\n",
		`{"level":"error","error":"database is locked","message":"saving node"}`, "a\x00b\x1b[31m\xff", "", "\n\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, log []byte) {
		if l := lastErrorLine(log); !utf8.ValidString(l) || utf8.RuneCountInString(l) > 300 || strings.ContainsFunc(l, unicode.IsControl) {
			t.Errorf("a person sees %q", l)
		}
	})
}

// FuzzPolicyFacts: a policy without the attribute never counts as one with it, and one that got it has all of its text
// still.
func FuzzPolicyFacts(f *testing.F) {
	for _, s := range []string{firstPolicy, `{}`, `{"nodeAttrs": [{"target": ["autogroup:member"], "attr": ["cache-network-maps"]}]}`,
		`{"nodeAttrs": [{"target": ["*"], "attr": ["cache-network-maps",]}], "tagOwners": {"tag:a": [], "tag:b": ["alice@"]}}`, `{"tagOwners": 1}`, `// nothing`, `{"nodeAttrs": null}`,
		`{"nodeAttrs": []}`, `[]`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		tags, cacheLine, err := policyFacts(text)
		if err != nil && (len(tags) > 0 || cacheLine) {
			t.Errorf("%q is not understood and has the tags %q, %v", text, tags, cacheLine)
		}
		if cacheLine && !strings.Contains(text, "cache") && !strings.Contains(text, `\u`) {
			t.Errorf("%q has no such attribute", text)
		}
		if out, err := addCacheLine(text); err == nil {
			if _, there, err := policyFacts(out); err != nil || !there || len(out) <= len(text) {
				t.Errorf("%q with the line is %q, %v", text, out, err)
			}
		}
	})
}

// FuzzRegistrationCode: what is pasted is taken for a code only when it is one, whole, and the name in a link is one.
func FuzzRegistrationCode(f *testing.F) {
	code := "hskey-authreq-" + strings.Repeat("aB3_", 6)
	for _, s := range []string{code, " " + code + "\n", "https://hs.example.com/register/" + code, "https://HS.example.com:443/register/" + code + "?a=b",
		"https://hs.example.com:8443/register/" + code, "https://a@hs.example.com/" + code, "hskey-auth-" + code, "https://hs.example.com/", "//" + code, "%zz", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		code, server, ok := registrationCode(text)
		if ok && (len(code) != 38 || !strings.HasPrefix(code, "hskey-authreq-") || !strings.Contains(text, code) || strings.ContainsFunc(code, unicode.IsSpace)) {
			t.Errorf("%q is read as the code %q", text, code)
		}
		if strings.ContainsAny(server, "/@ \n") || strings.HasSuffix(server, ":443") {
			t.Errorf("%q names the server %q", text, server)
		}
	})
}

// FuzzMarker: what a volume says is believed only when each value has the form it must have.
func FuzzMarker(f *testing.F) {
	for _, s := range []string{`{"domain":"hs.example.com","baseDomain":"tailnet.internal","version":"0.29.9"}`, `{"domain":"hs.example.com\n","baseDomain":"a.b","version":"0.29.9"}`,
		`{"domain":"hs.example.com:80","baseDomain":"a.b","version":"0.29"}`, `{}`, `null`, ``,
		`{"domain":"a.b","baseDomain":"c.d","version":"0.29.9","relays":{"relays":[{"hostId":"h3","regionId":900,"code":"home","name":"Ho\nme","hostName":"2001:db8::9","ipv6":"2001:db8::9"}]}}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, text []byte) {
		m, err := readMarker(text)
		if err != nil {
			return
		}
		if strings.ContainsAny(m.Domain+m.BaseDomain+m.Version, " \n\r\t:/\"{}#") || !strings.Contains(m.Domain, ".") {
			t.Errorf("%q is read as %+v", text, m)
		}
		if major, minor := minorOf(m.Version); major > 9999 || minor > 9999 {
			t.Errorf("%q is release %d.%d", m.Version, major, minor)
		}
		if err := checkRelays(m.Relays); err != nil {
			t.Errorf("%q has the relays %+v: %v", text, m.Relays, err)
		}
	})
}

// FuzzCopy: a copy of the data counts as whole only when all of it can be put back into a new volume.
func FuzzCopy(f *testing.F) {
	good := []file{{name: dataDir, mode: 0o700}, {name: dataDir + "db.sqlite", text: "x"}, {name: dataDir + "noise_private.key", text: "y"}}
	for _, more := range []file{{name: dataDir + "db.sqlite-wal", text: "z"}, {name: "../evil", text: "z"}, {name: dataDir + "../../evil", text: "z"}, {name: "/etc/shadow", text: "z"}} {
		packed, err := archive(append(slices.Clone(good), more), rigT0)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(packed.Bytes())
		f.Add(packed.Bytes()[:packed.Len()/2])
	}
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, packed []byte) {
		if whole(packed) != nil {
			return
		}
		has := map[string]bool{}
		for r := tar.NewReader(bytes.NewReader(packed)); ; {
			h, err := r.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			has[h.Name] = true
			if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir || !strings.HasPrefix(path.Clean("/x/"+h.Name)+"/", "/x/data/") {
				t.Errorf("%q of type %c is taken for the server's data", h.Name, h.Typeflag)
			}
		}
		if !has[dataDir+"db.sqlite"] || !has[dataDir+"noise_private.key"] {
			t.Errorf("a copy of %v is taken for whole", has)
		}
	})
}

// FuzzRelayList: of a relay list only values of the right form reach the file, which stays one line for each region.
func FuzzRelayList(f *testing.F) {
	for _, s := range []string{rigRelays, `{"Regions":{"1":{"RegionID":2}}}`, `{"Regions":{"900":{"RegionID":900,"RegionCode":"x","RegionName":"X","Nodes":[{"Name":"a","RegionID":900,"HostName":"a.b"}]}}}`,
		`{"Regions":{"1":{"RegionID":1,"RegionCode":"x","RegionName":"a\nb","Nodes":[{"Name":"a","RegionID":1,"HostName":"a b"}]}}}`, `null`, ``} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, list []byte) {
		regions, err := relayRegions(list)
		if err != nil {
			return
		}
		file, err := relayFile(regions)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(file, "\n"), "\n")
		if lines[0] != "regions:" || len(lines) != len(regions)+1 {
			t.Fatalf("%d regions are written as\n%s", len(regions), file)
		}
		for i, r := range regions {
			_, text, _ := strings.Cut(lines[i+1], ": ")
			var back region
			if err := json.Unmarshal([]byte(text), &back); err != nil || back.ID != r.ID || back.ID < 1 || back.ID >= ownRegions || len(back.Nodes) == 0 {
				t.Errorf("region %d is written as %s, %v", r.ID, text, err)
			}
		}
	})
}
