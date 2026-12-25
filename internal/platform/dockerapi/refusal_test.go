package dockerapi

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestTakenPort(t *testing.T) {
	const pre = "failed to set up container networking: driver failed programming external connectivity on endpoint web-1 (4f1c): "
	for text, want := range map[string]string{
		pre + "failed to bind host port 0.0.0.0:18090/tcp: address already in use":                                                            "18090",
		pre + "failed to bind host port for 0.0.0.0:8081:172.19.0.3:80/tcp: address already in use":                                           "8081",
		pre + "Bind for 0.0.0.0:9001 failed: port is already allocated":                                                                       "9001",
		pre + "Bind for :::9001 failed: port is already allocated":                                                                            "9001",
		pre + "failed to bind host port [2001:db8:1:2::3]:443/tcp: address already in use":                                                    "443",
		pre + "failed to bind host port for [2001:db8:1:2::3]:443:[fd00:10::2]:80/tcp: address already in use":                                "443",
		pre + "Bind for fd00:10:0::5:8443 failed: port is already allocated":                                                                  "8443",
		pre + "failed to bind host port for 2001:db8:1:2::3:443:172.19.0.3:80/tcp: address already in use":                                    "",
		pre + "failed to bind host port [::]:443/udp: address already in use":                                                                 "443",
		pre + "Error starting userland proxy: listen tcp4 0.0.0.0:80: bind: address already in use":                                           "80",
		" Container shop-web-1  Starting\nError response from daemon: " + pre + "Bind for 127.0.0.1:5432 failed: port is already allocated\n": "5432",
		"invalid pool request: Pool overlaps with other one on this address space":                                                            "",
		"failed to bind host port 192.0.2.1:80/tcp: cannot assign requested address":                                                          "",
		"failed to bind host port 192.0.2.1:80/tcp: cannot assign requested address\naddress already in use":                                  "",
	} {
		if got := TakenPort(text); got != want {
			t.Errorf("TakenPort(%q) = %q, want %q", text, got, want)
		}
	}
}

// The daemon quotes what is somebody's in most of these.
func TestCause(t *testing.T) {
	const create = "failed to create task for container: failed to create shim task: OCI runtime create failed: runc create failed: unable to start container process: "
	for text, want := range map[string]string{
		"driver failed programming external connectivity on endpoint web: Bind for 0.0.0.0:80 failed: port is already allocated":          "port 80 is already in use on this host; stop what uses it, or publish another port",
		"invalid pool request: Pool overlaps with other one on this address space":                                                        "the subnet overlaps",
		"all predefined address pools have been fully subnetted":                                                                          "no free subnet",
		"failed to bind host port 192.0.2.1:80/tcp: cannot assign requested address":                                                      "none of this host's",
		create + `error during container init: exec: "run --password placeholder\n x": executable file not found in $PATH`:                "is not in its image",
		create + `exec: "/placeholder": stat /placeholder: no such file or directory: unknown`:                                            "is not in its image",
		create + `exec: "/placeholder": permission denied: unknown`:                                                                       "may not be run",
		create + `chdir to cwd ("/placeholder") set in config.json failed: no such file or directory: unknown`:                            "working directory",
		create + `unable to apply apparmor profile: placeholder`:                                                                          "the kernel or AppArmor",
		"exec /placeholder: exec format error":                                                                                            "platform",
		"image with reference placeholder was found but does not provide the specified platform (linux/arm64)":                            "platform",
		`Conflict. The container name "/placeholder" is already in use by container "4f1c"`:                                               "another container has the name",
		"network with name placeholder already exists":                                                                                    "another network has the name",
		"write /var/lib/docker/placeholder: no space left on device":                                                                      "no space",
		`error gathering device information while adding custom device "/dev/placeholder": no such file or directory`:                     "a device",
		"Cannot restart container placeholder: joining network namespace of container: No such container: 4f1c":                           "is gone",
		"Cannot restart container placeholder: cannot join network namespace of a non running container: container placeholder is exited": "only while the one whose network it uses runs",
		"Cannot restart container placeholder: namespace path: lstat /proc/949570/ns/net: no such file or directory":                      "only while the one whose network it uses runs",
		"unknown or invalid runtime name: placeholder":                                                                                    "a runtime",
		`invalid mount config for type "bind": bind source path does not exist: /placeholder`:                                             "that the container mounts does not exist",
		"Cannot restart container placeholder: no such file or directory":                                                                 "that the container mounts does not exist",
		"Error response from daemon: Cannot restart container placeholder: no such file or directory\n":                                   "that the container mounts does not exist",
		"Cannot restart container placeholder: no such file or directory: placeholder":                                                    "",
		"failed to create task for container: failed to create shim task: OCI runtime create failed: unable to retrieve OCI runtime error (open /run/placeholder/log.json: no such file or directory): " +
			`exec: "runc": executable file not found in $PATH: <nil>: unknown`: "",
		`failed to set up container networking: driver failed programming external connectivity on endpoint placeholder: exec: "docker-proxy": executable file not found in $PATH`: "",
		"something about placeholder": "",
	} {
		got := Cause(text)
		if strings.Contains(got, "placeholder") || !strings.Contains(got, want) || (want == "") != (got == "") {
			t.Errorf("Cause(%q) = %q, want words of our own with %q", text, got, want)
		}
	}
}

func TestReason(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"one line": {&APIError{403, "invalid pool\n\trequest:\x1b[0m  Pool overlaps"}, "Docker answered: invalid pool request: [0m Pool overlaps"},
		"an ID": {&APIError{500, "Cannot restart container " + strings.Repeat("0123456789abcdef", 4) + ": no such file"},
			"Docker answered: Cannot restart container 0123456789ab: no such file"},
		"no text":   {&APIError{502, " "}, "Docker answered with status 502 and gave no reason"},
		"no answer": {errors.New("connection reset"), ""},
		"passwords": {&APIError{500, "mount //nas/x: data: addr=nas,username=bob,password=placeholder: see https://bob:placeholder@nas/x"},
			"Docker answered: mount //nas/x: data: addr=nas,username=bob,password=[redacted] see https://[redacted]@nas/x"},
	} {
		if got := Reason(tc.err); got != tc.want {
			t.Errorf("%s: Reason = %q, want %q", name, got, tc.want)
		}
	}
	if got := Reason(&APIError{500, strings.Repeat("ä", 2*maxReason)}); len([]rune(got)) != len("Docker answered: ")+maxReason+1 || !strings.HasSuffix(got, "ä…") {
		t.Errorf("a long reason has %d characters: %q", len([]rune(got)), got)
	}
}

func TestIsAnswer(t *testing.T) {
	if !IsAnswer(fmt.Errorf("x: %w", &APIError{StatusCode: 500})) || !IsAnswer(&APIError{StatusCode: 409}) || IsAnswer(ErrUnavailable) || IsAnswer(nil) {
		t.Error("IsAnswer does not tell an answer of the daemon from its absence")
	}
}
