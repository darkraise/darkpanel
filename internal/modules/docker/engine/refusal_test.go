package engine

import (
	"context"
	"errors"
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

// An error that joins an answer of Docker with others gets the stricter code,
// whichever comes first.
func TestQuoting(t *testing.T) {
	const words = "run --password placeholder"
	refused := fmt.Errorf("start: %w", &dockerapi.APIError{StatusCode: 500, Message: words})
	known := &dockerapi.APIError{StatusCode: 409, Message: `Conflict. The container name "/placeholder" is already in use by container "4f1c"`}
	unavailable := errcode.New(errcode.Unavailable, "no answer")
	for name, tc := range map[string]struct {
		err  error
		code errcode.Code
		says string
	}{
		"an answer":                      {refused, errcode.DockerFailed, "log on the host"},
		"with a deadline":                {errors.Join(refused, context.DeadlineExceeded), errcode.DockerFailed, "log on the host"},
		"after a deadline":               {errors.Join(context.DeadlineExceeded, refused), errcode.DockerFailed, "log on the host"},
		"with a code":                    {errors.Join(refused, unavailable), errcode.DockerFailed, "log on the host"},
		"after a code":                   {fmt.Errorf("x: %w", errors.Join(unavailable, refused)), errcode.DockerFailed, "log on the host"},
		"one of a known cause":           {errors.Join(known, context.DeadlineExceeded), errcode.DockerFailed, "another container has the name"},
		"one that lost its cause":        {errors.Join(unavailable, Failed("start", refused)), errcode.DockerFailed, "log on the host"},
		"beneath another code":           {errcode.Wrap(errcode.Unavailable, Failed("start", refused), "x"), errcode.DockerFailed, "log on the host"},
		"another code that is as strict": {errors.Join(unavailable, errcode.New(errcode.DatabasesEngineRefused, words)), errcode.DatabasesEngineRefused, "log on the host"},
		"no answer":                      {errors.Join(unavailable, context.DeadlineExceeded), errcode.InvalidInput, "no answer"},
		"nothing":                        {nil, errcode.InvalidInput, ""},
	} {
		if got := Quoting(errcode.InvalidInput, tc.err); got != tc.code {
			t.Errorf("%s: the code is %s, want %s", name, got, tc.code)
		}
		if tc.err == nil {
			continue
		}
		if got := ForEveryone(tc.err); strings.Contains(got, words) || !strings.Contains(got, tc.says) {
			t.Errorf("%s: everybody reads %q, want %q in it and none of Docker's words", name, got, tc.says)
		}
	}
	for _, e := range []*errcode.Error{Refused("x", errors.Join(context.DeadlineExceeded, refused)), Failed("x", errors.Join(unavailable, refused))} {
		if e.Code != errcode.DockerFailed {
			t.Errorf("a joined answer has the code %s", e.Code)
		}
	}
}
