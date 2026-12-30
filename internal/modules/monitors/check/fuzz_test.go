package check

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/netip"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/netguard"
)

func FuzzTarget(f *testing.F) {
	for _, s := range []string{
		"https://shop.example.com/health?token=x", "http://[2001:db8::1]:8080/a%2Fb;c", "http://h/a\"b?", "HTTP://H:81",
		"shop.example.com:443", "[fd12::1]:22", "192.168.1.1", "::1", "router", "http://169.254.169.254/",
		"http://[::ffff:a9fe:a9fe]/", "200-299,401", "100-599", "200, 204", "",
		"http://a/" + strings.Repeat("'", 700),
	} {
		for kind := range byte(4) {
			f.Add(kind, s)
		}
	}
	f.Fuzz(func(t *testing.T, kind byte, s string) {
		k := []string{KindHTTP, KindTCP, KindTLS, KindPing}[kind%4]
		if got, err := ParseTarget(k, s); err == nil {
			// A monitor keeps its address as typed. Written by net/url it can be longer, as a quote becomes %27, so
			// only one that is still within the limit has to be read again.
			if again, err := ParseTarget(k, got.String()); len(got.String()) <= maxTarget &&
				(err != nil || again.String() != got.String() || again.Address() != got.Address()) {
				t.Errorf("%s %q reads as %q, which reads as %q, %v", k, s, got, again, err)
			}
			if a, err := netip.ParseAddr(got.Host); err == nil && !netguard.Named.Allows(a) {
				t.Errorf("%s %q leads to %s, which is refused", k, s, a)
			}
			if (got.Port == 0) != (k == KindPing) || got.Host == "" {
				t.Errorf("%s %q has the host %q and the port %d", k, s, got.Host, got.Port)
			}
		}
		if got, err := ParseStatus(s); err == nil {
			if again, err := ParseStatus(got.String()); err != nil || again.String() != got.String() {
				t.Errorf("%q reads as %q, which reads as %q, %v", s, got, again, err)
			}
			if got.Has(99) || got.Has(600) {
				t.Errorf("%q holds a code that is none", s)
			}
		}
	})
}

func FuzzCertificate(f *testing.F) {
	p := newPKI(f)
	now := time.Now()
	good := p.leaf(f, func(c *x509.Certificate) { publicly(f, c) }, "shop.example.com")
	alone := certify(f, nil, "alone", nil)
	join := func(certs []*x509.Certificate) (out []byte) {
		for _, c := range certs {
			out = append(out, c.Raw...)
		}
		return out
	}
	f.Add(join(good.shown(p.sub)), "shop.example.com", int64(0))
	f.Add(join(good.shown()), "www.example.com", int64(100*24*3600))
	f.Add(join(alone.shown(p.root, p.sub)), "127.0.0.1", int64(-100*24*3600))
	f.Add(join(alone.redated(f, alone, "00000101000000+0100", "20600101000000+2400").shown()), "alone", int64(0))
	f.Add(join(good.redated(f, p.sub, "20200101000000Z", "99991231235959-0100").shown()), "shop.example.com", int64(0))
	roots := x509.NewCertPool()
	roots.AddCert(p.root.cert)
	faults := allFaults[:]
	f.Fuzz(func(t *testing.T, der []byte, name string, seconds int64) {
		shown, err := x509.ParseCertificates(der)
		if err != nil || len(shown) == 0 {
			return
		}
		for _, r := range []*x509.CertPool{roots, nil} {
			found, ends := judge(shown, name, r, now.Add(time.Duration(seconds%(1<<30))*time.Second))
			if ends.After(shown[0].NotAfter) {
				t.Errorf("it ends at %v, after the certificate itself at %v", ends, shown[0].NotAfter)
			}
			for _, fault := range found {
				if !strings.Contains(strings.Join(faults, " "), fault) {
					t.Errorf("an unknown fault: %q", fault)
				}
			}
			if _, err := json.Marshal(certificateOf(shown[0], ends, found, "")); err != nil {
				t.Errorf("a certificate from %v until %v cannot be sent: %v", shown[0].NotBefore, ends, err)
			}
		}
		text := issuerText(shown[0])
		if utf8.RuneCountInString(text) > maxIssuer || !utf8.ValidString(text) ||
			strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) {
			t.Errorf("the issuer reads as %q", text)
		}
	})
}

func FuzzEcho(f *testing.F) {
	m := echoMessage{id: [2]byte{1, 2}, body: [16]byte{3, 4, 5}}
	six := m
	six.six = true
	f.Add(m.request(2), false)
	f.Add(reply(m.request(2)), false)
	f.Add(reply(six.request(1)), true)
	f.Add([]byte{}, false)
	f.Fuzz(func(t *testing.T, packet []byte, v6 bool) {
		m := m
		m.six = v6
		number, ok := parseEcho(packet, m)
		if !ok {
			return
		}
		want := reply(m.request(number))
		if len(packet) != len(want) || packet[0] != want[0] || packet[1] != 0 || !bytes.Equal(packet[4:], want[4:]) {
			t.Errorf("%x is taken for the answer to request %d, which is %x", packet, number, want)
		}
	})
}

// pieces reads b in pieces of the sizes given, and in whole after them.
type pieces struct {
	b      []byte
	sizes  []byte
	read   int
	window int // the most that was asked for at once
}

func (p *pieces) Read(b []byte) (int, error) {
	p.window = max(p.window, len(b))
	if len(p.b) == 0 {
		return 0, io.EOF
	}
	n := min(len(p.b), len(b))
	if len(p.sizes) > 0 {
		n, p.sizes = min(n, int(p.sizes[0])+1), p.sizes[1:]
	}
	copy(b, p.b[:n])
	p.b, p.read = p.b[n:], p.read+n
	return n, nil
}

func FuzzFinder(f *testing.F) {
	f.Add(uint32(0), "hello", "", []byte{2, 1})
	for cut := range uint32(6) {
		f.Add(windowSize-cut, "hello", " world", []byte{})
	}
	f.Add(uint32(maxBody-5), "hello", "", []byte{255})
	f.Add(uint32(maxBody-4), "hello", "and more", []byte{255})
	f.Add(uint32(10), "aab", "aaab", []byte{0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, before uint32, text, after string, sizes []byte) {
		if text == "" || len(text) > maxText {
			return
		}
		body := append(bytes.Repeat([]byte{0xff}, int(before%(maxBody+100))), text+after...)
		p := &pieces{b: body, sizes: sizes}
		found, err := find(p, text)
		if want := bytes.Contains(body[:min(len(body), maxBody)], []byte(text)); found != want || err != nil {
			t.Errorf("%q after %d bytes: %v, %v; want %v", text, before%(maxBody+100), found, err, want)
		}
		if p.read > 1<<20 || p.window > 4<<10 {
			t.Errorf("read %d bytes, up to %d at once", p.read, p.window)
		}
	})
}
