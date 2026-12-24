package engine

import (
	"cmp"
	"errors"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// Refused is the error of err, an answer of the Docker Engine that ended a call.
// A common cause is docker.not_possible in words of Darkpanel's own; Docker's are
// docker.failed, whose detail only admins see. what, which may be "", comes
// before either.
func Refused(what string, err error) *errcode.Error {
	if what != "" {
		what += ": "
	}
	var answer *dockerapi.APIError
	if errors.As(err, &answer) {
		if why := dockerapi.Cause(answer.Message); why != "" {
			return errcode.Wrap(errcode.DockerNotPossible, err, what+why)
		}
	}
	return errcode.Wrap(errcode.DockerFailed, err, what+dockerapi.Reason(err))
}

// Failed is the error of a call that failed with err, answered or not, and wraps
// nothing: what it follows may have changed the host.
func Failed(what string, err error) *errcode.Error {
	if !dockerapi.IsAnswer(err) {
		return errcode.New(errcode.Unavailable, what+": "+err.Error())
	}
	e := Refused(what, err)
	return errcode.New(e.Code, e.Detail)
}

// Quoting is the code of a text that gives all of what err says: code, or the one
// that keeps it for admins, also where err joins an answer of Docker with others.
func Quoting(code errcode.Code, err error) errcode.Code {
	if dockerapi.IsAnswer(err) {
		return errcode.DockerFailed
	}
	return cmp.Or(forAdmins(err), code)
}

// forAdmins is the first code in err, joined ones included, whose detail is for
// admins, "" for none.
func forAdmins(err error) errcode.Code {
	switch e := err.(type) { //nolint:errorlint // it goes through the chain itself, because errors.As ends at the first code
	case *errcode.Error:
		if e.Code.AdminDetail() {
			return e.Code
		}
		return forAdmins(e.Err)
	case interface{ Unwrap() error }:
		return forAdmins(e.Unwrap())
	case interface{ Unwrap() []error }:
		for _, err := range e.Unwrap() {
			if c := forAdmins(err); c != "" {
				return c
			}
		}
	}
	return ""
}

// ForEveryone is what err says, for a text that not only admins read and that no
// code keeps for them. The caller logs err.
func ForEveryone(err error) string {
	if dockerapi.IsAnswer(err) {
		e := Refused("", err)
		return Beside("", e.Code, e.Detail)
	}
	return Beside("", Quoting("", err), err.Error())
}

// Beside is detail, that of an error with the code its, for a message whose code
// is code. Where only its keeps the detail for admins, its title takes the place.
func Beside(code, its errcode.Code, detail string) string {
	if its.AdminDetail() && !code.AdminDetail() {
		return its.Title() + ", and the agent's log on the host says why"
	}
	return detail
}
