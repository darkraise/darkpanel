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

	// A host can claim any number of names. Of one so many are looked at, since that many can be monitored already.
	maxSuggested = 300
	maxClaimed   = maxMonitors + maxSuggested
)

// site is an address that a source knows.
type site struct {
	source string // in words
	host   string // the id of the host it belongs to, "" for none
	url    string
	accept bool   // any certificate, because its own is self-signed
	status string // the accepted codes, "" for the default
	rank   int    // of the source, the best first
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

// headscaleSites is the health of each server, for which it asks its database: its other pages answer without that. A
// server that only its host tells of is left out, since that can name any website.
func headscaleSites(ctx context.Context, env core.Env, hosts map[string]string) (sites []site, err error) {
	out, err := ask[struct {
		Servers []struct {
			HostID, Domain string
			Recorded       bool
		}
	}](ctx, env, "", "headscale.server.list")
	for _, s := range out.Servers {
		if s.Domain == "" || !s.Recorded { // without a name the host has only the data of an earlier server
			continue
		}
		sites = append(sites, site{source: "Headscale server on " + hosts[s.HostID], host: s.HostID, url: address("https", s.Domain, "/health")})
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
	more  bool // names than are looked at
	off   int  // proxy hosts that are turned off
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
			if p.more = len(p.sites) == maxClaimed; p.more {
				break
			}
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
	out := SuggestionList{Suggestions: []Suggestion{}, Unreadable: []string{}, Unlisted: []string{}}
	var sites []site
	// The best source comes first: its address is the one that is suggested.
	for _, source := range []func(context.Context, core.Env, map[string]string) ([]site, error){panelSites, derpSites, headscaleSites, tunnelSites} {
		more, err := source(ctx, env, hosts)
		if err != nil {
			return SuggestionList{}, err
		}
		sites = append(sites, more...)
	}
	unlisted := map[string]bool{} // sources with names for which there is no room
	claims := askAll(ctx, env, withProxy, hosts)
	for i, p := range claims {
		if p.err != nil {
			out.Unreadable = append(out.Unreadable, hosts[withProxy[i]])
			if errcode.From(p.err).Code != errcode.HostOffline {
				env.Log.Warn("monitors: a host did not say which proxy hosts it has", "host", withProxy[i], "error", p.err)
			}
		}
		if p.more {
			unlisted[p.sites[0].source] = true
		}
		out.TurnedOff += p.off
	}
	if err := ctx.Err(); err != nil {
		return SuggestionList{}, err
	}
	for n := range maxClaimed { // the hosts take turns, so that one with very many names leaves room for the others
		for i, p := range claims {
			if n < len(p.sites) {
				p.sites[n].rank = i + 1
				sites = append(sites, p.sites[n])
			}
		}
	}

	byName, known := map[string][]site{}, map[string]bool{}
	for _, s := range sites {
		t, err := check.ParseTarget(check.KindHTTP, s.url)
		switch {
		case err != nil: // a wildcard, or another name that no monitor could have
		case watched[t.Host]:
			known[t.Host] = true
		case byName[t.Host] != nil || len(byName) < maxSuggested:
			byName[t.Host] = append(byName[t.Host], s)
		default:
			unlisted[s.source] = true
		}
	}
	out.Monitored = len(known)
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		s := suggest(byName[name], hosts)
		if s.Name = freeName(name, taken); namePattern.MatchString(s.Name) {
			taken[s.Name] = true
			out.Suggestions = append(out.Suggestions, s)
		}
	}
	out.Unlisted = slices.AppendSeq(out.Unlisted, maps.Keys(unlisted))
	slices.Sort(out.Unlisted)
	return out, nil
}

// suggest makes one suggestion of what the sources know about a name.
func suggest(known []site, hosts map[string]string) Suggestion {
	slices.SortStableFunc(known, func(a, b site) int { return cmp.Compare(a.rank, b.rank) })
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
