package engine

import (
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

// Beside is detail, that of an error with the code its, for a message whose code
// is code. Where only its keeps the detail for admins, its title takes the place.
func Beside(code, its errcode.Code, detail string) string {
	if its.AdminDetail() && !code.AdminDetail() {
		return its.Title() + ", and the agent's log on the host says why"
	}
	return detail
}
