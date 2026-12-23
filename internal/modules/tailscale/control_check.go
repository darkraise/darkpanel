package tailscale

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

// controlCheckWait is how long a control server has to answer a check.
const controlCheckWait = 10 * time.Second

// controlCheck is tailscale.control.check: it asks from this host, which needs no Tailscale for it, whether a device
// could sign in at a control server.
func (t ts) controlCheck() core.ActionDef {
	return core.DefineRead[ControlCheckInput, ControlCheck](core.ActionSpec{
		Name: ID + ".control.check", Summary: "Check whether this host could sign in at a control server, such as a Headscale server.",
		Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin,
	}, controlCheckHandler{t: t})
}

type controlCheckHandler struct{ t ts }

func (h controlCheckHandler) Read(ctx context.Context, env core.Env, in ControlCheckInput) (ControlCheck, error) {
	origin, err := loginServer(in.LoginServer)
	if err != nil {
		return ControlCheck{}, err
	}
	r := h.t.probeControl(ctx, env, origin)
	return ControlCheck{State: string(r.State), Detail: r.Detail, Version: r.Version, ServerKey: r.ServerKey, Cloudflare: r.Cloudflare}, nil
}

// loginServer reads the control server that a person named.
func loginServer(s string) (origin string, err error) {
	if origin, err = control.ParseServer(s); err != nil {
		return "", nodeLoginInvalid("/loginServer", err.Error())
	}
	return origin, nil
}

func (t ts) probeControl(ctx context.Context, env core.Env, origin string) control.Result {
	ctx, cancel := within(ctx, env.Clock, controlCheckWait)
	defer cancel()
	return t.d.probe(ctx, origin)
}

// The releases of Tailscale from which on a client can do something with a Headscale server.
var (
	headscaleAccepts = release{1, 80}  // Headscale 0.29 signs it in
	keepsAddresses   = release{1, 104} // it restarts with its addresses while the server is down
)

// release is a major and minor version of Tailscale.
type release struct{ major, minor int }

// clientVersion reads the release out of the version that tailscaled names, such as 1.104.1-t0a1b2c3d4-g5e6f7a8b9.
func clientVersion(version string) (r release, ok bool) {
	major, rest, _ := strings.Cut(version, ".")
	minor, _, _ := strings.Cut(rest, ".")
	a, errA := strconv.ParseUint(major, 10, 16)
	b, errB := strconv.ParseUint(minor, 10, 16)
	if errA != nil || errB != nil {
		return release{}, false
	}
	return release{int(a), int(b)}, true
}

// olderThan reports whether the client names a release before r; one that names none that can be read is not taken for
// an old one.
func olderThan(version string, r release) bool {
	v, ok := clientVersion(version)
	return ok && (v.major < r.major || v.major == r.major && v.minor < r.minor)
}

// ClientTooOld reports whether a tailscaled of this version is too old to sign in at the Headscale server that
// Darkpanel runs.
func ClientTooOld(version string) bool { return olderThan(version, headscaleAccepts) }

// ClientForgets reports whether a tailscaled of this version loses its addresses when it restarts while its Headscale
// server is down.
func ClientForgets(version string) bool { return olderThan(version, keepsAddresses) }

// ClientTooOldError refuses a client that ClientTooOld reports; server is the release of Headscale, empty when unknown.
func ClientTooOldError(server, version string) error {
	return core.Definite(errcode.New(errcode.TailscaleClientTooOld, fmt.Sprintf("%s accepts Tailscale %d.%d and later; this host runs %s",
		strings.TrimSpace("Headscale "+server), headscaleAccepts.major, headscaleAccepts.minor, version)))
}
