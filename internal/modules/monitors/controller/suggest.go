package controller

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

const (
	maxAsked = 8 // hosts at once
	askTime  = 10 * time.Second
	allAsked = 40 * time.Second // a browser gets its answer within 60

	maxMonitorName = 64
	behindAccess   = "200-299,401,403" // what a proxy answers whom its access list keeps out
)

// site is an address that a source knows.
type site struct {
	source string // in words
	host   string // the id of the host it belongs to, "" for none
	url    string
	accept bool   // any certificate, because its own is self-signed
	status string // the accepted codes, "" for the default
}

// address is the URL of path at a host, which can be an IPv6 address. Sources can write a name in different cases.
func address(scheme, host, path string) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + strings.ToLower(host) + path
}

// ask reads what an action without input answers, of the controller or of a host.
func ask[Out any](ctx context.Context, env core.Env, host, action string) (out Out, err error) {
	raw, err := (*dispatcher.Load()).Read(ctx, env.Principal, host, core.ActionRef{Name: action, Version: 1}, json.RawMessage(`{}`))
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("monitors: read the answer of %s: %w", action, err)
	}
	return out, nil
}

// panelSites is the name of this panel, when it has one.
func panelSites(ctx context.Context, env core.Env, _ map[string]string) ([]site, error) {
	out, err := ask[struct {
		Exposure *struct{ Hostname, HostID, State string }
	}](ctx, env, "", "panel.exposure.status")
	if err != nil || out.Exposure == nil || out.Exposure.State != "open" {
		return nil, err
	}
	return []site{{source: "This panel", host: out.Exposure.HostID, url: address("https", out.Exposure.Hostname, "/healthz")}}, nil
}

func derpSites(ctx context.Context, env core.Env, hosts map[string]string) (sites []site, err error) {
	out, err := ask[struct {
		Servers []struct{ HostID, HostName, Mode string }
	}](ctx, env, "", "derp.server.list")
	for _, s := range out.Servers {
		sites = append(sites, site{source: "DERP server on " + hosts[s.HostID], host: s.HostID, url: address("https", s.HostName, "/derp/probe"),
			accept: s.Mode == "ip"})
	}
	return sites, err
}

func tunnelSites(ctx context.Context, env core.Env, _ map[string]string) (sites []site, err error) {
	out, err := ask[struct {
		Hostnames []struct{ Hostname, Service, Phase string }
	}](ctx, env, "", "cloudflare.hostname.list")
	for _, h := range out.Hostnames {
		scheme, _, _ := strings.Cut(h.Service, "://")
		if h.Phase == "active" && (scheme == "http" || scheme == "https") {
			sites = append(sites, site{source: "Cloudflare tunnel", url: address("https", h.Hostname, "/")})
		}
	}
	return sites, err
}

// proxies is what a host knows of its Nginx Proxy Manager.
type proxies struct {
	sites []site
	off   int // proxy hosts that are turned off
	err   error
}

func askProxies(ctx context.Context, env core.Env, id, name string) (p proxies) {
	out, err := ask[struct {
		Items []struct {
			Domains                     []string
			CertificateID, AccessListID int
			Enabled                     *bool // missing in the answer of an older agent
		}
	}](ctx, env, id, "npm.proxyhost.list")
	if errcode.From(err).Code == errcode.NotFound { // it has none
		return p
	}
	for _, h := range out.Items {
		if h.Enabled != nil && !*h.Enabled {
			p.off++
			continue
		}
		s := site{source: "Nginx Proxy Manager on " + name, host: id}
		scheme := "http"
		if h.CertificateID != 0 {
			scheme = "https"
		}
		if h.AccessListID != 0 {
			s.status = behindAccess
		}
		for _, domain := range h.Domains {
			s.url = address(scheme, domain, "/")
			p.sites = append(p.sites, s)
		}
	}
	p.err = err
	return p
}

// askAll asks the hosts with these ids for their proxies, several at once.
func askAll(ctx context.Context, env core.Env, ids []string, hosts map[string]string) []proxies {
	ctx, cancel := context.WithTimeout(ctx, allAsked)
	defer cancel()
	out := make([]proxies, len(ids))
	slots := make(chan struct{}, maxAsked)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				out[i].err = ctx.Err()
				return
			}
			defer func() { <-slots }()
			ctx, cancel := context.WithTimeout(ctx, askTime)
			defer cancel()
			out[i] = askProxies(ctx, env, id, hosts[id])
		})
	}
	wg.Wait()
	return out
}

// freeName makes a name for a monitor of a host name, unlike those in taken, which are in lower case.
func freeName(host string, taken map[string]bool) string {
	base := strings.TrimLeft(strings.ReplaceAll(host, ":", "-"), "-_")
	name := base[:min(len(base), maxMonitorName)]
	for n := 2; taken[name]; n++ {
		suffix := fmt.Sprintf("-%d", n)
		name = base[:min(len(base), maxMonitorName-len(suffix))] + suffix
	}
	return name
}

type suggestionList struct{}

func (suggestionList) Read(ctx context.Context, env core.Env, _ NoInput) (SuggestionList, error) {
	q := env.DB.Read()
	hosts, withProxy, err := knownHosts(ctx, q)
	if err != nil {
		return SuggestionList{}, err
	}
	taken, watched, err := monitored(ctx, q)
	if err != nil {
		return SuggestionList{}, err
	}
	out := SuggestionList{Suggestions: []Suggestion{}, Unreadable: []string{}}
	var sites []site
	// The best source comes first: its address is the one that is suggested.
	for _, source := range []func(context.Context, core.Env, map[string]string) ([]site, error){panelSites, derpSites, tunnelSites} {
		more, err := source(ctx, env, hosts)
		if err != nil {
			return SuggestionList{}, err
		}
		sites = append(sites, more...)
	}
	for i, p := range askAll(ctx, env, withProxy, hosts) {
		if p.err != nil {
			out.Unreadable = append(out.Unreadable, hosts[withProxy[i]])
			if errcode.From(p.err).Code != errcode.HostOffline {
				env.Log.Warn("monitors: a host did not say which proxy hosts it has", "host", withProxy[i], "error", p.err)
			}
		}
		sites, out.TurnedOff = append(sites, p.sites...), out.TurnedOff+p.off
	}
	if err := ctx.Err(); err != nil {
		return SuggestionList{}, err
	}

	byName := map[string][]site{}
	for _, s := range sites {
		// A wildcard is no name to check, and neither is one that no monitor could have.
		if t, err := check.ParseTarget(check.KindHTTP, s.url); err == nil {
			byName[t.Host] = append(byName[t.Host], s)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		if watched[name] {
			out.Monitored++
			continue
		}
		s := suggest(byName[name], hosts)
		if s.Name = freeName(name, taken); namePattern.MatchString(s.Name) {
			taken[s.Name] = true
			out.Suggestions = append(out.Suggestions, s)
		}
	}
	return out, nil
}

// suggest makes one suggestion of what the sources know about a name, the best of them first.
func suggest(known []site, hosts map[string]string) Suggestion {
	s := Suggestion{Target: known[0].url, AcceptUntrusted: known[0].accept, Sources: []string{}}
	owners := map[string]bool{}
	for _, k := range known {
		if !slices.Contains(s.Sources, k.source) {
			s.Sources = append(s.Sources, k.source)
		}
		if hosts[k.host] != "" {
			owners[k.host] = true
		}
		s.ExpectStatus = cmp.Or(s.ExpectStatus, k.status)
	}
	if len(owners) == 1 {
		for id := range owners {
			s.HostID, s.HostName = id, hosts[id]
		}
	}
	return s
}

// knownHosts answers the names of all hosts by id, and the ids of those that can have an Nginx Proxy Manager, by name.
func knownHosts(ctx context.Context, q querier) (names map[string]string, withProxy []string, err error) {
	rows, err := q.QueryContext(ctx, `SELECT h.id, h.name, h.state = ? AND coalesce(s.enabled, 0) FROM core_hosts h
		LEFT JOIN core_module_state s ON s.host_id = h.id AND s.module_id = 'npm' ORDER BY h.name, h.id`, core.HostEnrolled)
	if err != nil {
		return nil, nil, fmt.Errorf("monitors: read the hosts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	names = map[string]string{}
	for rows.Next() {
		var id, name string
		var proxy bool
		if err := rows.Scan(&id, &name, &proxy); err != nil {
			return nil, nil, fmt.Errorf("monitors: read the hosts: %w", err)
		}
		if names[id] = name; proxy {
			withProxy = append(withProxy, id)
		}
	}
	return names, withProxy, rows.Err()
}

// monitored answers the names of all monitors, and the hosts whose websites are watched, all in lower case.
func monitored(ctx context.Context, q querier) (names, hosts map[string]bool, err error) {
	rows, err := q.QueryContext(ctx, `SELECT name, kind, target FROM monitors_monitors`)
	if err != nil {
		return nil, nil, fmt.Errorf("monitors: read the monitors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	names, hosts = map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var name, kind, target string
		if err := rows.Scan(&name, &kind, &target); err != nil {
			return nil, nil, fmt.Errorf("monitors: read the monitors: %w", err)
		}
		names[strings.ToLower(name)] = true
		if t, err := check.ParseTarget(kind, target); err == nil && kind == check.KindHTTP {
			hosts[strings.ToLower(t.Host)] = true
		}
	}
	return names, hosts, rows.Err()
}

// referrer says what the revocation or the deletion of a host means for the monitors that belong to it or that it checks.
func referrer(ctx context.Context, q coreactions.GroupQuerier, hostID string, deleted bool) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, host_id IS ?1, place_id IS ?1 FROM monitors_monitors WHERE ?1 IN (host_id, place_id) ORDER BY name`, hostID)
	if err != nil {
		return nil, fmt.Errorf("read the monitors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var belong, checked []string
	for rows.Next() {
		var name string
		var mine, here bool
		if err := rows.Scan(&name, &mine, &here); err != nil {
			return nil, fmt.Errorf("read the monitors: %w", err)
		}
		if mine {
			belong = append(belong, name)
		}
		if here {
			checked = append(checked, name)
		}
	}
	// say names the monitors before what one of them does, or several do.
	var out []string
	say := func(names []string, one, several string) {
		switch {
		case len(names) == 1:
			out = append(out, "monitor "+names[0]+" "+one)
		case len(names) > 1:
			out = append(out, "monitors "+enumerate(names, maxNamed)+" "+several)
		}
	}
	until := "until it is enrolled again or another host is chosen"
	if deleted {
		until = "until another host is chosen"
		say(belong, "stays and belongs to no host", "stay and belong to no host")
	}
	say(checked, "is checked from it and is not measured "+until, "are checked from it and are not measured "+until)
	return out, rows.Err()
}
