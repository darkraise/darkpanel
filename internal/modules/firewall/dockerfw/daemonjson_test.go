package dockerfw

import (
	"reflect"
	"strings"
	"testing"
)

// TestDaemonBackend puts the backend into daemon.json and takes it out again,
// which gives the same bytes back.
func TestDaemonBackend(t *testing.T) {
	const alone = "{\n  \"firewall-backend\": \"iptables\"\n}\n"
	for _, tt := range []struct{ name, file, want string }{
		{"no file, or an empty one", "", alone},
		{"a blank file", " \r\n\n", alone + " \r\n\n"},
		{"an object without settings", `{}`, `{"firewall-backend": "iptables"}`},
		{"one over two lines", "{\n}\n", "{\"firewall-backend\": \"iptables\"\n}\n"},
		{"two blanks", "{\n  \"log-driver\": \"json-file\"\n}\n",
			"{\n  \"firewall-backend\": \"iptables\",\n  \"log-driver\": \"json-file\"\n}\n"},
		{"tabs and nested objects", "{\n\t\"log-opts\": {\n\t\t\"max-size\": \"10m\"\n\t},\n\t\"dns\": [\"192.0.2.53\"]\n}\n",
			"{\n\t\"firewall-backend\": \"iptables\",\n\t\"log-opts\": {\n\t\t\"max-size\": \"10m\"\n\t},\n\t\"dns\": [\"192.0.2.53\"]\n}\n"},
		{"CRLF", "{\r\n    \"debug\": true\r\n}\r\n", "{\r\n    \"firewall-backend\": \"iptables\",\r\n    \"debug\": true\r\n}\r\n"},
		{"no newline at the end", "\n{\n  \"debug\": true\n}", "\n{\n  \"firewall-backend\": \"iptables\",\n  \"debug\": true\n}"},
		{"one line", `{"debug":true,"dns":[]}`, `{"firewall-backend": "iptables","debug":true,"dns":[]}`},
		{"one line with blanks", `{ "debug": true }`, `{ "firewall-backend": "iptables", "debug": true }`},
		{"braces, commas and the key inside values", `{"a": "},{\"firewall-backend\": 1", "b": {"firewall-backend": "nftables"}}`,
			`{"firewall-backend": "iptables","a": "},{\"firewall-backend\": 1", "b": {"firewall-backend": "nftables"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := PinBackend([]byte(tt.file))
			if err != nil || string(got) != tt.want {
				t.Fatalf("PinBackend(%q):\n%q, %v\nwant\n%q", tt.file, got, err, tt.want)
			}
			if o, err := ReadDaemon(got); err != nil || o.Backend == nil || *o.Backend != BackendIPTables {
				t.Errorf("ReadDaemon of it: %+v, %v", o, err)
			}
			if back, err := UnpinBackend(got); err != nil || string(back) != tt.file {
				t.Errorf("UnpinBackend(%q):\n%q, %v\nwant\n%q", got, back, err, tt.file)
			}
		})
	}
}

// TestUnpinBackendEdited: the file is the admin's, who may have changed it since.
func TestUnpinBackendEdited(t *testing.T) {
	for _, tt := range []struct{ name, file, want string }{
		{"a setting added to our file", "{\n  \"firewall-backend\": \"iptables\",\n  \"debug\": true\n}\n", "{\n  \"debug\": true\n}\n"},
		{"our file written anew", `{"firewall-backend":"iptables"}`, `{}`},
		{"moved to the end", "{\n  \"debug\": true,\n  \"firewall-backend\": \"iptables\"\n}\n", "{\n  \"debug\": true\n}\n"},
		{"moved between others", `{"a": 1, "firewall-backend": "iptables", "b": 2}`, `{"a": 1, "b": 2}`},
		{"blanks before the commas", `{"a": 1 , "firewall-backend" : "iptables" , "b": 2}`, `{"a": 1 , "b": 2}`},
		{"another key twice", `{"a": 1, "firewall-backend": "iptables", "a": 2}`, `{"a": 1, "a": 2}`},

		{"another backend", `{"firewall-backend": "nftables", "a": 1}`, ""},
		{"an empty value", `{"firewall-backend": "", "a": 1}`, ""},
		{"set a second time", `{"firewall-backend": "iptables", "firewall-backend": "nftables"}`, ""},
		{"taken out by hand", `{"a": {"firewall-backend": "iptables"}}`, ""},
		{"an empty file", " \n", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := tt.want
			if want == "" {
				want = tt.file // left as it is
			}
			if got, err := UnpinBackend([]byte(tt.file)); err != nil || string(got) != want {
				t.Errorf("UnpinBackend(%q):\n%q, %v\nwant\n%q", tt.file, got, err, want)
			}
		})
	}
	if got, err := UnpinBackend([]byte(`{"firewall-backend": "iptables", s3cret`)); err == nil || got != nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("a file that is no JSON any more: %q, %v; want an error that repeats nothing of it", got, err)
	}
}

func TestPinBackendRefuses(t *testing.T) {
	const already = `it sets "firewall-backend" already`
	for _, tt := range []struct{ name, file, want string }{
		{"a byte order mark", "\ufeff{}", "it starts with a byte order mark"},
		{"another encoding", "{\"a\": \"s3cret\xff\"}", "it is not UTF-8"},
		{"the backend set", `{"firewall-backend": "nftables"}`, already},
		{"the backend set as we would", `{"firewall-backend": "iptables"}`, already},
		{"an empty backend", `{"a": 1, "firewall-backend": ""}`, already},
		{"the backend in other letters", `{"firewall\u002dbackend": null}`, already},
		{"a repeated key", "{\n  \"s3cret\": 1,\n  \"b\": 2,\n  \"s3cret\": 3\n}", "line 4 repeats a key"},
		{"a fault", "{\n  \"a\": 1,\n  s3cret\n}", "line 3 is not valid JSON"},
		{"a string over two lines", "{\n  \"a\": \"s3cret\n\"}", "line 2 is not valid JSON"},
		{"a comma too many", "{\n  \"a\": 1,\n}\n", "line 3 is not valid JSON"},
		{"no end", "{\n  \"a\": 1\n", "line 2 is not valid JSON"},
		{"text behind the object", "{}\ns3cret", "line 2 is not valid JSON"},
		{"a list", `["s3cret"]`, "it does not hold one JSON object"},
		{"null", `null`, "it does not hold one JSON object"},
	} {
		if got, err := PinBackend([]byte(tt.file)); err == nil || err.Error() != tt.want || got != nil {
			t.Errorf("%s: %q, %v; want the error %q", tt.name, got, err, tt.want)
		}
	}
}

func TestReadDaemon(t *testing.T) {
	backend := func(b Backend) *Backend { return &b }
	for _, tt := range []struct {
		name, file string
		want       DaemonOptions
		err        string
	}{
		{"no file, or an empty one", "", DaemonOptions{}, ""},
		{"a blank file", " \n", DaemonOptions{}, ""},
		{"none of the settings", `{"debug": true, "log-opts": {"iptables": false}}`, DaemonOptions{}, ""},
		{"every setting", `{"firewall-backend": "nftables", "iptables": false, "ip6tables": false, "ip-forward": false, "allow-direct-routing": true}`,
			DaemonOptions{Backend: backend(BackendNFTables), NoIPTables: true, NoIP6Tables: true, NoIPForward: true, AllowDirectRouting: true}, ""},
		{"Docker's defaults", `{"firewall-backend": "iptables", "iptables": true, "ip6tables": true, "ip-forward": true, "allow-direct-routing": false}`,
			DaemonOptions{Backend: backend(BackendIPTables)}, ""},
		{"an empty backend", `{"firewall-backend": ""}`, DaemonOptions{Backend: backend("")}, ""},
		{"a byte order mark, which Docker takes", "\ufeff" + `{"firewall-backend": "nftables"}`, DaemonOptions{Backend: backend(BackendNFTables)}, ""},
		{"the last of two", `{"firewall-backend": "nftables", "firewall-backend": "iptables"}`, DaemonOptions{Backend: backend(BackendIPTables)}, ""},
		{"a value Docker does not know", `{"firewall-backend": "s3cret"}`, DaemonOptions{}, `"firewall-backend" has a value that Docker does not know`},
		{"a value of another kind", `{"iptables": "s3cret"}`, DaemonOptions{}, `"iptables" has a value that Docker does not know`},
		{"null, which leaves the default", `{"firewall-backend": null, "iptables": null}`, DaemonOptions{}, ""},
		{"a key in other letters, which Docker refuses", `{"IPTables": false}`, DaemonOptions{}, ""},
		{"another encoding", "{\"a\": \"s3cret\xff\"}", DaemonOptions{}, "it is not UTF-8"},
		{"a fault", "{\n  s3cret\n}", DaemonOptions{}, "line 2 is not valid JSON"},
		{"a list", `["s3cret"]`, DaemonOptions{}, "it does not hold one JSON object"},
	} {
		got, err := ReadDaemon([]byte(tt.file))
		if !reflect.DeepEqual(got, tt.want) || (err == nil) != (tt.err == "") || err != nil && err.Error() != tt.err {
			t.Errorf("%s: %+v, %v; want %+v, %q", tt.name, got, err, tt.want, tt.err)
		}
	}
}
