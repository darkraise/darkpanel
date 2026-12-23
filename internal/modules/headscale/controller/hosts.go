package controller

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

const (
	hostsAtOnce = 8
	askTime     = 10 * time.Second
	// readTime is what a host has for the status of its server, which itself takes up to 10 seconds.
	readTime = 15 * time.Second
)

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// host is a host of the fleet.
type host struct {
	id, name     string
	enrolled     bool
	local        bool // the controller runs there
	off          bool // this module is turned off there
	unavailable  bool // it cannot be used there, as without Docker
	tailscaleOff bool
	old          bool // its agent is from before this module
}

const hostQuery = `WITH reported AS (SELECT host_id, module_id FROM core_module_state WHERE reason IS NOT '` + coreactions.ReasonNotReported + `')
	SELECT h.id, h.name, h.state = 'enrolled', h.is_local,
	EXISTS (SELECT 1 FROM core_module_state WHERE host_id = h.id AND module_id = '` + moduleID + `' AND enabled = 0),
	EXISTS (SELECT 1 FROM core_module_state WHERE host_id = h.id AND module_id = '` + moduleID + `' AND available = 0),
	EXISTS (SELECT 1 FROM core_module_state WHERE host_id = h.id AND module_id = '` + tailscale.ID + `' AND enabled = 0),
	EXISTS (SELECT 1 FROM reported WHERE host_id = h.id) AND NOT EXISTS (SELECT 1 FROM reported WHERE host_id = h.id AND module_id = '` + moduleID + `')
	FROM core_hosts h`

func scanHost(row interface{ Scan(...any) error }) (h host, err error) {
	err = row.Scan(&h.id, &h.name, &h.enrolled, &h.local, &h.off, &h.unavailable, &h.tailscaleOff, &h.old)
	return h, err
}

// loadHosts lists every host by name.
func loadHosts(ctx context.Context, q querier) ([]host, error) {
	rows, err := q.QueryContext(ctx, hostQuery+` ORDER BY h.name, h.id`)
	if err != nil {
		return nil, fmt.Errorf("headscale: read the hosts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []host
	for rows.Next() {
		h, err := scanHost(rows)
		if err != nil {
			return nil, fmt.Errorf("headscale: read the hosts: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("headscale: read the hosts: %w", err)
	}
	return out, nil
}

func loadHost(ctx context.Context, q querier, id string) (host, error) {
	h, err := scanHost(q.QueryRowContext(ctx, hostQuery+` WHERE h.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return host{}, refuse(errcode.NotFound, "no host %s", id)
	} else if err != nil {
		return host{}, fmt.Errorf("headscale: read host %s: %w", id, err)
	}
	return h, nil
}

// each runs f for 0 to n-1, at most atOnce of them side by side, and returns once all have ended.
func each(n, atOnce int, f func(i int)) {
	slots := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			f(i)
		})
	}
	wg.Wait()
}

// ask reads from h what an action answers there, within limit.
func ask[Out any](ctx context.Context, env core.Env, h host, limit time.Duration, action string, in any) (out Out, err error) {
	input, err := json.Marshal(in)
	if err != nil {
		return out, fmt.Errorf("headscale: %w", err)
	}
	return answer[Out](ctx, env, h, limit, action, func(ctx context.Context, a core.AgentClient) (json.RawMessage, error) {
		return a.Read(ctx, env.Principal, core.ActionRef{Name: action, Version: 1}, input)
	})
}

// nodeOf reads the state of Tailscale on h.
func nodeOf(ctx context.Context, env core.Env, h host) (tailscale.Status, error) {
	const resource = tailscale.ID + ".status"
	return answer[tailscale.Status](ctx, env, h, askTime, resource, func(ctx context.Context, a core.AgentClient) (json.RawMessage, error) {
		return a.Resource(ctx, env.Principal, resource)
	})
}

func answer[Out any](ctx context.Context, env core.Env, h host, limit time.Duration, what string,
	call func(context.Context, core.AgentClient) (json.RawMessage, error)) (out Out, err error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	agent, err := env.Agents.Agent(ctx, h.id)
	var raw json.RawMessage
	if err == nil {
		raw, err = call(ctx, agent)
	}
	if err != nil {
		return out, unread(h, what, err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("headscale: read the answer of %s to %s: %w", h.name, what, err)
	}
	return out, nil
}

// unread says why h did not answer. What an agent refuses itself has its own words; every other error knows h by its id
// or not at all, or tells of the connection.
func unread(h host, what string, err error) error {
	cause := fmt.Errorf("headscale: ask %s for %s: %w", h.name, what, err)
	switch errcode.From(err).Code {
	case errcode.HostOffline:
		return errcode.Wrap(errcode.HostOffline, cause, h.name+" is offline")
	case errcode.ActionUnknown:
		return errcode.Wrap(errcode.ModuleUnavailable, cause, "the agent of "+h.name+" is too old for this; update it first")
	case errcode.Internal:
		if errors.Is(err, context.DeadlineExceeded) {
			return errcode.Wrap(errcode.ModuleUnavailable, cause, h.name+" did not answer in time")
		}
		return errcode.Wrap(errcode.ModuleUnavailable, cause, "the agent of "+h.name+" did not answer")
	}
	return cause
}

// reason is what a person reads of an error of unread.
func reason(err error) string {
	return cmp.Or(errcode.From(err).Detail, "the host could not be read")
}

// online reports whether an agent is connected. One that is slow to greet the controller is.
func online(ctx context.Context, env core.Env, id string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := env.Agents.Agent(ctx, id)
	return err == nil || errcode.From(err).Code != errcode.HostOffline
}

// originOf is where devices sign in at the server of a name, which its host's agent told: the name at port 443 and
// nothing else, so that no agent makes the controller or another host call something inside.
func originOf(domain string) (string, error) {
	origin, err := control.ParseServer("https://" + domain)
	if err != nil || origin != "https://"+domain || strings.Contains(domain, ":") {
		return "", refuse(errcode.HeadscaleNotReady, "the host reports the server name %q, which is no DNS name", domain)
	}
	return origin, nil
}

func statusOf(ctx context.Context, env core.Env, h host) (wire.Status, error) {
	return ask[wire.Status](ctx, env, h, readTime, moduleID+".server.status", wire.StatusInput{})
}

// serverOf reads the server of h for a change of it, and refuses a host without one.
func serverOf(ctx context.Context, env core.Env, h host) (wire.Status, error) {
	if h.off {
		return wire.Status{}, turnedOff(h)
	}
	st, err := statusOf(ctx, env, h)
	if err == nil && !st.Deployed {
		err = refuse(errcode.HeadscaleNotDeployed, "host %s runs no Headscale server", h.name)
	}
	return st, err
}

func turnedOff(h host) error {
	return refuse(errcode.ModuleUnavailable, "Headscale is turned off on %s", h.name)
}
