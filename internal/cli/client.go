package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// maxResponseBytes bounds the response body the CLI reads.
const maxResponseBytes = 16 << 20

// client talks to the network API with a bearer token, or to the controller
// socket without one.
type client struct {
	base  string // scheme and host, no trailing slash
	token string // "" sends no Authorization header
	http  *http.Client
	// asked is set for the network API: checkServer has not been answered as
	// long as it is false. The copies of a client share it.
	asked *bool
	// check is what to look at when base is no controller.
	check string
}

// newSocketClient returns a client that reaches the controller socket at
// path (spec section 14); the peer credentials are the authentication.
func newSocketClient(path string) *client {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		c, err := d.DialContext(ctx, "unix", path)
		if err != nil {
			return nil, fmt.Errorf("controller socket %s: %w", path, err)
		}
		return c, nil
	}}
	return &client{base: "http://controller", http: &http.Client{Transport: tr, Timeout: requestTimeout}}
}

// waiting is c with the time that action s may take to answer added to the
// limit of its requests.
func (c *client) waiting(s core.ActionSpec) *client {
	hc, longer := *c.http, *c
	hc.Timeout += s.AnswerLimit()
	longer.http = &hc
	return &longer
}

// sessionPath answers a request without credentials with auth.required on
// every controller, which other programs hardly do. /healthz says too little:
// many programs have one that answers {"status":"ok"}.
const sessionPath = "/api/v1/auth/session"

// checkServer asks the server at c.base, once per command and without the
// token, whether it is a controller. A token, or a password in an input, must
// not go to the program that holds the port of a mistaken address.
func (c *client) checkServer(ctx context.Context) error {
	if c.asked == nil || *c.asked {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+sessionPath, nil)
	if err != nil {
		return fmt.Errorf("GET %s: %w", sessionPath, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", sessionPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("GET %s: read the answer: %w", sessionPath, err)
	}
	var problem *problemError
	switch err := answerError(http.MethodGet, sessionPath, resp, data); {
	case !errors.As(err, &problem) || !errcode.Known(problem.Code):
		return fmt.Errorf("%s answered %s: no Darkpanel controller answers there, so neither the command nor an API token was sent; check %s",
			serverOf(c.base), resp.Status, c.check)
	case problem.Code != errcode.AuthRequired:
		return problem
	}
	*c.asked = true
	return nil
}

// refusal is answerError with what to do about a missing or refused token.
func (c *client) refusal(method, path string, resp *http.Response, data []byte) error {
	err := answerError(method, path, resp, data)
	var problem *problemError
	if c.asked != nil && errors.As(err, &problem) && problem.Code == errcode.AuthRequired {
		problem.Hint = "the controller refused the API token: it is wrong, expired or revoked, or its user is disabled"
		if c.token == "" {
			problem.Hint = "set " + EnvToken + " to an API token; the web page API tokens creates one"
		}
	}
	return err
}

// do sends a request with body as JSON (nil sends none) and decodes a 2xx
// answer into out (nil discards it). An answer in problem details is a
// *problemError; any other failure is a plain error.
func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode the request: %w", err)
		}
		r = bytes.NewReader(b)
	}
	if err := c.checkServer(ctx); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("%s %s: read the answer: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return c.refusal(method, path, resp, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: decode the answer: %w", method, path, err)
	}
	return nil
}

// answerError turns a non-2xx answer into a *problemError when it carries
// problem details with a code, else into a plain error naming the status.
func answerError(method, path string, resp *http.Response, data []byte) error {
	if mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err == nil && mt == "application/problem+json" {
		var p struct {
			Status int                  `json:"status"`
			Detail string               `json:"detail"`
			Code   errcode.Code         `json:"code"`
			Errors []errcode.FieldError `json:"errors"`
		}
		if json.Unmarshal(data, &p) == nil && p.Code != "" {
			return &problemError{Status: resp.StatusCode, Code: p.Code, Detail: p.Detail, Fields: p.Errors}
		}
	}
	return fmt.Errorf("%s %s: unexpected answer %s", method, path, resp.Status)
}
