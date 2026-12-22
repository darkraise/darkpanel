package check

import (
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func TestParseTarget(t *testing.T) {
	name63 := strings.Repeat("a", 63)
	longest := strings.Join([]string{name63, name63, name63, strings.Repeat("b", 61)}, ".")
	for _, tt := range []struct {
		kind, target, host string
		port               uint16
	}{
		{KindHTTP, "https://shop.example.com", "shop.example.com", 443},
		{KindHTTP, "http://shop.example.com/a/b?token=x&y=%20z", "shop.example.com", 80},
		{KindHTTP, "HTTPS://Shop.Example.com:8443/", "Shop.Example.com", 8443},
		{KindHTTP, "http://[2001:db8::1]:8080/health", "2001:db8::1", 8080},
		{KindHTTP, "http://[::1]/", "::1", 80},
		{KindHTTP, "http://127.0.0.1:3000", "127.0.0.1", 3000},
		{KindHTTP, "https://nas/", "nas", 443},
		{KindHTTP, "https://my_host.lan/?", "my_host.lan", 443},
		{KindHTTP, "https://" + longest + "/", longest, 443},
		{KindTCP, "db.internal:5432", "db.internal", 5432},
		{KindTCP, "10.0.0.5:22", "10.0.0.5", 22},
		{KindTCP, "[fd12:3456::1]:22", "fd12:3456::1", 22},
		{KindTLS, "mail.example.com:993", "mail.example.com", 993},
		{KindPing, "router", "router", 0},
		{KindPing, "192.168.1.1", "192.168.1.1", 0},
		{KindPing, "2001:db8::1", "2001:db8::1", 0},
	} {
		got, err := ParseTarget(tt.kind, tt.target)
		if err != nil || got.Host != tt.host || got.Port != tt.port || (got.URL != nil) != (tt.kind == KindHTTP) {
			t.Errorf("%s %q = %+v, %v; want host %q and port %d", tt.kind, tt.target, got, err, tt.host, tt.port)
			continue
		}
		again, err := ParseTarget(tt.kind, got.String())
		if err != nil || again.String() != got.String() || again.Address() != got.Address() {
			t.Errorf("%s %q reads as %q, which reads as %q, %v", tt.kind, tt.target, got, again, err)
		}
		if strings.ContainsAny(got.Address(), "?/") {
			t.Errorf("%s %q: the address %q holds the path or the query", tt.kind, tt.target, got.Address())
		}
	}
	for _, tt := range []struct{ kind, target, want string }{
		{KindHTTP, "", "must begin with http:// or https://"},
		{KindHTTP, "shop.example.com", "must begin with http:// or https://"},
		{KindHTTP, "ftp://shop.example.com/", "must begin with http:// or https://"},
		{KindHTTP, "http:shop.example.com", "must begin with http:// or https://"},
		{KindHTTP, "https://user:secret@shop.example.com/", "leave out the user name"},
		{KindHTTP, "https://user@shop.example.com/", "leave out the user name"},
		{KindHTTP, "https://shop.example.com/#top", "leave out #"},
		{KindHTTP, "https://shop.example.com/#", "leave out #"},
		{KindHTTP, "https://shop.example.com/a b", "printable ASCII"},
		{KindHTTP, "https://shop.example.com/\n", "printable ASCII"},
		{KindHTTP, "https://bücher.example/", "printable ASCII"},
		{KindHTTP, "https://shop.example.com/%zz", "not a valid URL"},
		{KindHTTP, "https:///path", "the host must be"},
		{KindHTTP, "https://shop.example.com:/", "the port must be"},
		{KindHTTP, "https://shop.example.com:0/", "the port must be"},
		{KindHTTP, "https://shop.example.com:0443/", "the port must be"},
		{KindHTTP, "https://shop.example.com:65536/", "the port must be"},
		{KindHTTP, "https://" + strings.Repeat("a", 2048), "at most 2048"},
		{KindHTTP, "https://" + longest + "b/", "the host must be"},
		{KindHTTP, "https://" + name63 + "a.example/", "the host must be"},
		{KindHTTP, "https://shop..example.com/", "the host must be"},
		{KindHTTP, "https://shop.example.com./", "the host must be"},
		{KindHTTP, "https://-shop.example.com/", "the host must be"},
		{KindHTTP, "https://shop-.example.com/", "the host must be"},
		{KindHTTP, "http://2130706433/", "the host must be"},
		{KindHTTP, "http://127.1/", "the host must be"},
		{KindHTTP, "http://[shop.example.com]/", "not a valid URL"},
		{KindHTTP, "https://shop.example.com:https/", "not a valid URL"},
		{KindHTTP, "http://169.254.169.254/latest/meta-data", "no monitor may check 169.254.169.254"},
		{KindHTTP, "http://[::ffff:169.254.169.254]/", "no monitor may check ::ffff:169.254.169.254"},
		{KindHTTP, "http://[fe80::1%25eth0]/", "no monitor may check fe80::1%eth0"},
		{KindTCP, "db.internal", "a host and a port"},
		{KindTCP, "db.internal:http", "the port must be"},
		{KindTCP, "2001:db8::1", "in brackets"},
		{KindTCP, "2001:db8::1:443", "in brackets"},
		{KindTCP, "[db.internal]:22", "the host must be"},
		{KindTCP, "[10.0.0.5]:22", "the host must be"},
		{KindTCP, "[::1:22", "the host must be"},
		{KindTCP, ":22", "the host must be"},
		{KindTLS, "https://shop.example.com", "the port must be"},
		{KindTLS, "224.0.0.1:443", "no monitor may check 224.0.0.1"},
		{KindPing, "", "the host must be"},
		{KindPing, "router:80", "the host must be"},
		{KindPing, "[::1]", "the host must be"},
		{KindPing, "0.0.0.0", "no monitor may check 0.0.0.0"},
		{"dns", "example.com", "http, tcp, tls or ping"},
	} {
		got, err := ParseTarget(tt.kind, tt.target)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s %q = %+v, %v; want an error with %q", tt.kind, tt.target, got, err, tt.want)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("the error of %q repeats the password: %v", tt.target, err)
		}
	}
}

func TestParseStatus(t *testing.T) {
	ten := strings.TrimSuffix(strings.Repeat("100,", 10), ",")
	for _, tt := range []struct {
		in, text string
		has, not []int
	}{
		{"", "200-299", []int{200, 204, 299}, []int{199, 300, 404}},
		{"200", "200", []int{200}, []int{201}},
		{"200-299, 401 ,403", "200-299,401,403", []int{200, 401, 403}, []int{400, 402}},
		{"100-599", "100-599", []int{100, 599}, []int{99, 600}},
		{ten, ten, []int{100}, []int{101}},
	} {
		s, err := ParseStatus(tt.in)
		if err != nil || s.String() != tt.text {
			t.Errorf("ParseStatus(%q) = %q, %v; want %q", tt.in, s, err, tt.text)
			continue
		}
		for _, code := range tt.has {
			if !s.Has(code) {
				t.Errorf("%q does not hold %d", tt.in, code)
			}
		}
		for _, code := range tt.not {
			if s.Has(code) {
				t.Errorf("%q holds %d", tt.in, code)
			}
		}
	}
	for _, in := range []string{"99", "600", "2xx", "200-", "-299", "299-200", "200,", ",", " ", "+200", "0200", "200-299-300", ten + ",100"} {
		if s, err := ParseStatus(in); err == nil {
			t.Errorf("ParseStatus(%q) = %q, want an error", in, s)
		}
	}
}

func TestCheckErrors(t *testing.T) {
	paths := func(c Check) []string {
		var out []string
		for _, e := range c.Errors() {
			out = append(out, e.Path)
		}
		return out
	}
	for _, c := range []Check{
		{Kind: KindHTTP, Target: "https://shop.example.com", TimeoutSeconds: 1},
		{Kind: KindHTTP, Target: "http://shop.example.com", ExpectStatus: "200", ExpectText: strings.Repeat("x", 200), NoRedirects: true, AcceptUntrusted: true, TimeoutSeconds: 30},
		{Kind: KindTLS, Target: "10.0.0.5:443", ServerName: "shop.example.com", AcceptUntrusted: true, TimeoutSeconds: 10},
		{Kind: KindTLS, Target: "proxy:443", ServerName: "10.0.0.5", TimeoutSeconds: 10},
		{Kind: KindTCP, Target: "db:5432", TimeoutSeconds: 10},
		{Kind: KindPing, Target: "router", TimeoutSeconds: 10},
	} {
		if errs := c.Errors(); errs != nil {
			t.Errorf("%+v: %+v, want no error", c, errs)
		}
	}
	for _, tt := range []struct {
		check Check
		want  []string
	}{
		{Check{Kind: "dns", Target: "example.com", TimeoutSeconds: 10}, []string{"/kind"}},
		{Check{Kind: KindHTTP, Target: "shop", ServerName: "x", ExpectStatus: "2xx", ExpectText: strings.Repeat("x", 201), TimeoutSeconds: 31},
			[]string{"/target", "/serverName", "/expectStatus", "/expectText", "/timeoutSeconds"}},
		{Check{Kind: KindTLS, Target: "shop:443", ServerName: "two words", ExpectStatus: "200", ExpectText: "x", NoRedirects: true},
			[]string{"/serverName", "/expectStatus", "/expectText", "/noRedirects", "/timeoutSeconds"}},
		{Check{Kind: KindTCP, Target: "shop:443", AcceptUntrusted: true, TimeoutSeconds: 10}, []string{"/acceptUntrusted"}},
		{Check{Kind: KindPing, Target: "169.254.169.254", ServerName: "x", TimeoutSeconds: 10}, []string{"/target", "/serverName"}},
	} {
		if got := paths(tt.check); !slices.Equal(got, tt.want) {
			t.Errorf("%+v: errors at %q, want %q", tt.check, got, tt.want)
		}
	}
	want := errcode.FieldError{Path: "/target",
		Message: "no monitor may check 169.254.169.254: link-local, multicast and cloud metadata addresses are refused"}
	if got := (Check{Kind: KindPing, Target: "169.254.169.254", TimeoutSeconds: 10}).Errors(); len(got) != 1 || got[0] != want {
		t.Errorf("a metadata address: %+v, want %+v", got, want)
	}
}
