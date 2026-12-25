package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/known"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/npm"
)

const (
	serverPort = 8080
	// certificateSpare is how long a certificate must still be valid to be used again. Nginx Proxy Manager renews its
	// certificates, but one that it cannot renew ends.
	certificateSpare = 7 * 24 * time.Hour
)

// part is a step of a composite; each follows the one before it. What a person typed reaches an input only as a
// reference to the composite's own, because the engine reads every "${" as one.
type part struct {
	id, host, action string
	input            map[string]any
	atItsTurn        bool   // it depends on what the steps before it make
	says             string // for a step that the plan of the change does not dry-run
}

func sequence(parts ...part) ([]core.Step, error) {
	steps := make([]core.Step, len(parts))
	var after []string
	for i, p := range parts {
		input, err := json.Marshal(p.input)
		if err != nil {
			return nil, fmt.Errorf("headscale: %w", err)
		}
		steps[i] = core.Step{ID: p.id, Host: p.host, Action: core.ActionRef{Name: p.action, Version: 1}, Input: input, After: after, DeferPlan: p.atItsTurn, Says: p.says}
		after = []string{p.id}
	}
	return steps, nil
}

// result reads the output of a step.
func result(steps map[string]json.RawMessage, id string, into any) error {
	raw, ok := steps[id]
	if !ok {
		return errors.New("headscale: the change has no output of its " + id + " step")
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("headscale: the output of the step %s: %w", id, err)
	}
	return nil
}

type deployComposer struct{}

func (deployComposer) Steps(ctx context.Context, env core.Env, in wire.DeployInput) ([]core.Step, error) {
	h, err := loadHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return nil, err
	}
	if h.off {
		return nil, turnedOff(h)
	}
	if err := nameFree(ctx, env, h, in.Domain); err != nil {
		return nil, err
	}
	st, err := statusOf(ctx, env, h)
	if err != nil {
		return nil, err
	}
	if st.Deployed {
		return nil, refuse(errcode.HeadscaleAlreadyDeployed, "host %s already runs the Headscale server %s", h.name, st.Domain)
	}
	run := map[string]any{"domain": "${input.domain}"}
	if in.BaseDomain != "" {
		run["baseDomain"] = "${input.baseDomain}"
	}
	if in.UseExisting {
		run["useExisting"] = true
	}
	server := part{id: "server", host: h.id, action: moduleID + ".server.run", input: run}
	if in.Proxy == wire.ProxyOwn {
		return sequence(server)
	}
	certificate, taken, err := proxyReady(ctx, env, h, in.Domain)
	if err != nil {
		return nil, err
	}
	if taken != nil {
		return nil, refuse(errcode.HeadscaleNameTaken, "Nginx Proxy Manager on %s already has a proxy host for %s; remove it there first", h.name, in.Domain)
	}
	proxy := publication(h, in.Domain, "${input.domain}", "${steps.server.output.address}", certificate)
	proxy[0].atItsTurn = true
	return sequence(append([]part{publicCheck, server}, proxy...)...)
}

func (deployComposer) Output(ctx context.Context, env core.Env, in wire.DeployInput, steps map[string]json.RawMessage) (wire.Deployed, error) {
	var server wire.Run
	if err := result(steps, "server", &server); err != nil {
		return wire.Deployed{}, err
	}
	// The server runs whatever becomes of this, and the service reads its host within a minute.
	if err := remember(ctx, env, in, server.Address); err != nil {
		env.Log.Warn("headscale: a server that was deployed is not in the list yet", "host", in.HostID, "error", err)
	}
	return wire.Deployed{URL: server.URL}, nil
}

// nameFree refuses a name that another host of the fleet serves. What is stored of that host can be a minute old, so it
// is asked again; one that does not answer still has its server.
func nameFree(ctx context.Context, env core.Env, h host, domain string) error {
	servers, err := known.Servers(ctx, env.DB)
	if err != nil {
		return err
	}
	for _, s := range servers {
		if s.HostID == h.id || s.Domain != domain {
			continue
		}
		other, err := loadHost(ctx, env.DB.Read(), s.HostID)
		if err != nil {
			return err
		}
		if st, err := statusOf(ctx, env, other); err == nil && st.Domain != domain {
			continue
		}
		return refuse(errcode.HeadscaleNameTaken, "%s is served by %s; remove that server first, or remove %s from the fleet if it no longer exists",
			domain, other.name, other.name)
	}
	return nil
}

// publicCheck is the first step of whatever publishes a server.
var publicCheck = part{id: "public", action: npm.ID + ".public.check", input: map[string]any{"hostId": "${input.hostId}"}, says: npm.PublicCheckSays}

// proxyReady refuses a host whose Nginx Proxy Manager cannot publish a server. It returns the certificate that this has
// for the name already, 0 for none, and the proxy host that serves the name, nil for none.
func proxyReady(ctx context.Context, env core.Env, h host, domain string) (certificate int, taken *npm.ProxyHostView, err error) {
	asking, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	if _, err := npm.Public(asking, env, h.id); errcode.From(err).Code == errcode.NPMNotPublic {
		return 0, nil, refuse(errcode.NPMNotPublic, "%s", strings.ReplaceAll(errcode.From(err).Detail, h.id, h.name))
	} else if err != nil {
		return 0, nil, unread(h, npm.ID+".public.check", err)
	}
	if p, found, err := proxyHost(ctx, env, h, domain); err != nil {
		return 0, nil, err
	} else if found {
		return 0, &p, nil
	}
	list, err := ask[npm.CertificateList](ctx, env, h, askTime, npm.ID+".certificate.list", npm.CertificateListInput{})
	if err != nil {
		return 0, nil, err
	}
	until := env.Clock.Now().Add(certificateSpare)
	for _, c := range list.Items {
		if ends := certificateEnd(c.ExpiresOn); len(c.Domains) == 1 && strings.EqualFold(c.Domains[0], domain) && ends.After(until) {
			certificate, until = c.ID, ends
		}
	}
	return certificate, nil, nil
}

// certificateEnd reads when a certificate of Nginx Proxy Manager ends, the zero time when that cannot be read.
func certificateEnd(s string) time.Time {
	for _, layout := range []string{time.RFC3339, time.DateTime} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// publication is what publishes a server through the Nginx Proxy Manager of its host. The certificate comes last but
// one, since only so many are issued for a name in a week: nothing is left to fail after it but the proxy host.
func publication(h host, name, domain, address string, certificate int) []part {
	parts := []part{{id: "network", host: h.id, action: npm.ID + ".network.attach", says: "connects Nginx Proxy Manager to the server's network, " + known.Container,
		input: map[string]any{"network": known.Container, "claimant": moduleID, "target": known.Container}}}
	proxy := map[string]any{"domains": []string{domain}, "forwardScheme": "http", "forwardHost": address, "forwardPort": serverPort,
		"certificateId": certificate, "sslForced": true, "hsts": true, "websockets": true}
	with := "the certificate that is there for it"
	if certificate == 0 {
		with = "the new certificate"
		parts = append(parts, part{id: "cert", host: h.id, action: npm.ID + ".certificate.request", input: map[string]any{"domains": []string{domain}}})
		proxy["certificateId"] = "${steps.cert.output.id}"
	}
	return append(parts, part{id: "proxy", host: h.id, action: npm.ID + ".proxyhost.add", input: proxy,
		says: npm.ProxyHostSays([]string{name}, "the server on port "+strconv.Itoa(serverPort), with, 0, true)})
}

type publishComposer struct{}

func (publishComposer) Steps(ctx context.Context, env core.Env, in wire.HostInput) ([]core.Step, error) {
	h, err := loadHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return nil, err
	}
	st, err := serverOf(ctx, env, h)
	if err != nil {
		return nil, err
	}
	if st.Phase != wire.PhaseReady {
		return nil, refuse(errcode.HeadscaleNotReady, "%s on %s cannot be published now: %s", st.Domain, h.name, trouble(st))
	}
	// Both are what the agent says, and stand in the steps as they are.
	if _, err := originOf(st.Domain); err != nil {
		return nil, err
	}
	address, err := netip.ParseAddr(st.Address)
	if err != nil || !address.Is4() { // the zone of an IPv6 address can be any text
		return nil, refuse(errcode.HeadscaleNotReady, "%s does not say where its server listens", h.name)
	}
	certificate, taken, err := proxyReady(ctx, env, h, st.Domain)
	switch {
	case err != nil:
		return nil, err
	case taken != nil && !taken.Enabled:
		return nil, refuse(errcode.HeadscaleNameTaken, "Nginx Proxy Manager on %s already has a proxy host for %s, which is turned off; turn it on there", h.name, st.Domain)
	case taken != nil && !taken.Websockets:
		return nil, refuse(errcode.HeadscaleNameTaken,
			"Nginx Proxy Manager on %s already has a proxy host for %s, with WebSockets off; turn them on there, since no device can sign in without them", h.name, st.Domain)
	case taken != nil && taken.Reserved == ActionPublish:
		return nil, refuse(errcode.HeadscaleNameTaken, "%s is published through Nginx Proxy Manager on %s already", st.Domain, h.name)
	case taken != nil:
		return nil, refuse(errcode.HeadscaleNameTaken, "Nginx Proxy Manager on %s already has a proxy host for %s; remove it there first", h.name, st.Domain)
	}
	return sequence(slices.Concat([]part{publicCheck}, publication(h, st.Domain, st.Domain, address.String(), certificate))...)
}

func (publishComposer) Output(_ context.Context, _ core.Env, _ wire.HostInput, steps map[string]json.RawMessage) (wire.Deployed, error) {
	var proxy npm.ProxyHostView
	if err := result(steps, "proxy", &proxy); err != nil {
		return wire.Deployed{}, err
	}
	if len(proxy.Domains) != 1 {
		return wire.Deployed{}, errors.New("headscale: the proxy host was made without the server's name")
	}
	return wire.Deployed{URL: "https://" + proxy.Domains[0]}, nil
}

type unpublishComposer struct{}

func (unpublishComposer) Steps(ctx context.Context, env core.Env, in wire.HostInput) ([]core.Step, error) {
	h, err := loadHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return nil, err
	}
	st, err := serverOf(ctx, env, h)
	if err != nil {
		return nil, err
	}
	if st.Proxy != wire.ProxyNPM {
		return nil, invalid("/hostId", "Darkpanel does not publish %s on %s through Nginx Proxy Manager", st.Domain, h.name)
	}
	if _, err := originOf(st.Domain); err != nil {
		return nil, err
	}
	return sequence(
		part{id: "proxy", host: h.id, action: npm.ID + ".proxyhost.remove", input: map[string]any{"domain": st.Domain}},
		part{id: "network", host: h.id, action: npm.ID + ".network.detach", input: map[string]any{"network": "", "claimant": moduleID}},
	)
}

func (unpublishComposer) Output(_ context.Context, _ core.Env, _ wire.HostInput, steps map[string]json.RawMessage) (wire.Unpublished, error) {
	var proxy npm.ProxyHostView
	if err := result(steps, "proxy", &proxy); err != nil {
		return wire.Unpublished{}, err
	}
	return wire.Unpublished{Domain: strings.Join(proxy.Domains, ", ")}, nil
}

// trouble says why the server st cannot be asked or changed, to stand after a colon.
func trouble(st wire.Status) string {
	switch {
	case st.Phase == wire.PhaseCreating:
		return "it is being set up"
	case st.Phase == wire.PhaseUpdating:
		return "it is being updated"
	case st.Busy != "":
		return "it is stopped for a " + st.Busy
	case st.LastError != "":
		return st.LastError
	case st.Container == wire.ContainerRunning:
		return "its host cannot reach it"
	}
	return "its container does not run"
}
