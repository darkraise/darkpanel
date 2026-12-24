package engine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// Docker's own words stand under a code whose detail only admins see, and
// under no other.
func TestRefused(t *testing.T) {
	const words = "run --password placeholder"
	for name, tc := range map[string]struct {
		message string
		code    errcode.Code
	}{
		"a known cause": {`unable to start container process: exec: "` + words + `": executable file not found in $PATH`, errcode.DockerNotPossible},
		"another one":   {"what is " + words, errcode.DockerFailed},
	} {
		err := fmt.Errorf("start: %w", &dockerapi.APIError{StatusCode: 500, Message: tc.message})
		for _, e := range []*errcode.Error{Refused("container web", err), Failed("container web", err)} {
			if e.Code != tc.code || !strings.HasPrefix(e.Detail, "container web: ") || strings.Contains(e.Detail, words) != e.Code.AdminDetail() {
				t.Errorf("%s: %s %q, want %s", name, e.Code, e.Detail, tc.code)
			}
			if strings.Contains(Beside(errcode.Unavailable, e.Code, e.Detail), words) {
				t.Errorf("%s: beside another code its message holds Docker's words", name)
			}
		}
	}
	if e := Failed("list", dockerapi.ErrUnavailable); e.Code != errcode.Unavailable {
		t.Errorf("without an answer the code is %s, want %s", e.Code, errcode.Unavailable)
	}
	if got := Beside(errcode.DockerFailed, errcode.DockerFailed, words); got != words {
		t.Errorf("beside a code that keeps it for admins the detail is %q", got)
	}
}
