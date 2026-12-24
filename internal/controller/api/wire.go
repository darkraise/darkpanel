// Package api serves the controller's HTTP API (spec section 12) on the
// network listeners and the break-glass routes on the controller socket
// (spec section 14).
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/controller/auth"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// MaxBodyBytes is the largest request body the API reads (spec section 12).
const MaxBodyBytes = 1 << 20

const problemContentType = "application/problem+json"

// problem is an RFC 9457 problem details body (spec section 12).
type problem struct {
	Type   string               `json:"type"`
	Title  string               `json:"title"`
	Status int                  `json:"status"`
	Detail string               `json:"detail"`
	Code   errcode.Code         `json:"code"`
	Errors []errcode.FieldError `json:"errors,omitempty"`
}

// writeProblem answers err as problem details. A code outside the registry
// becomes internal, and a request that was cut off, because the controller
// stops or its client left, unavailable. Both, and an internal failure, carry
// only the code's title and no field errors, because neither the detail nor
// the cause of an internal failure is client-safe; the cause is logged
// instead. So do codes whose detail is for admins of the host: what a host
// answered goes through refuse, which knows who asks.
func writeProblem(w http.ResponseWriter, log *slog.Logger, err error) {
	answerProblem(w, log, err, false)
}

// refuse answers err, by which hostID or the controller, "", refused p.
func (s *Server) refuse(w http.ResponseWriter, p core.Principal, hostID string, err error) {
	answerProblem(w, s.log, err, p.HostAccess().On(hostID).Allows(core.ScopeAdmin))
}

func answerProblem(w http.ResponseWriter, log *slog.Logger, err error, admin bool) {
	e := errcode.From(err)
	code, level := e.Code, slog.LevelError
	switch {
	case !errcode.Known(code):
		code = errcode.Internal
	case code == errcode.Internal && errors.Is(err, context.Canceled):
		code = errcode.Unavailable
	}
	status := code.Status()
	if status != http.StatusInternalServerError {
		level = slog.LevelInfo
	}
	p := problem{Type: "about:blank", Title: code.Title(), Status: status, Detail: e.Detail, Code: code, Errors: e.Fields}
	if status >= http.StatusInternalServerError {
		log.Log(context.Background(), level, "api: request failed", "code", e.Code, "err", err)
	}
	switch {
	case code == errcode.Internal, code != e.Code, !admin && code.AdminDetail():
		p.Detail, p.Errors = "", nil
	case !admin:
		p.Detail = e.ForEveryone()
	}
	if p.Detail == "" {
		p.Detail = code.Title()
	}
	var ra *auth.RetryAfterError
	if code == errcode.RateLimited && errors.As(err, &ra) {
		w.Header().Set("Retry-After", strconv.Itoa(ra.Seconds()))
	}
	b, merr := json.Marshal(p)
	if merr != nil {
		panic(fmt.Sprintf("api: marshal problem: %v", merr)) // strings, ints and field errors always marshal
	}
	w.Header().Set("Content-Type", problemContentType)
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// writeJSON answers v as JSON with status. A value that does not marshal,
// such as invalid raw output, is answered as internal.
func writeJSON(w http.ResponseWriter, log *slog.Logger, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		writeProblem(w, log, fmt.Errorf("api: marshal response: %w", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// decodeBody reads one JSON object into dst. The body must be sent as
// application/json, hold at most MaxBodyBytes, name no field dst lacks and
// hold nothing after the object.
func decodeBody(w http.ResponseWriter, r *http.Request, dst any) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return errcode.New(errcode.UnsupportedMediaType, "send the request body with Content-Type: application/json")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return decodeError(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return decodeError(err)
		}
		return errcode.New(errcode.InvalidJSON, "the request body holds more than one JSON value")
	}
	return nil
}

func decodeError(err error) error {
	var (
		tooLarge  *http.MaxBytesError
		syntax    *json.SyntaxError
		wrongType *json.UnmarshalTypeError
	)
	detail := "the request body is not valid JSON"
	switch {
	case errors.As(err, &tooLarge):
		return errcode.New(errcode.TooLarge, fmt.Sprintf("the request body exceeds %d bytes", MaxBodyBytes))
	case errors.Is(err, io.EOF):
		detail = "the request body is empty"
	case errors.Is(err, io.ErrUnexpectedEOF):
		detail = "the request body ends early"
	case errors.As(err, &syntax):
		detail = fmt.Sprintf("malformed JSON at byte %d", syntax.Offset)
	case errors.As(err, &wrongType) && wrongType.Field == "":
		detail = "the request body must be a JSON object"
	case errors.As(err, &wrongType):
		detail = fmt.Sprintf("field %q has the wrong type", wrongType.Field)
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		detail = strings.TrimPrefix(err.Error(), "json: ")
	}
	return errcode.New(errcode.InvalidJSON, detail)
}
