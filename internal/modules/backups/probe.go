package backups

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/platform"
)

const probeDetailMax = 300

// probeTimeout bounds the probe's restic call. Tests shorten it.
var probeTimeout = controller.ProbeTimeout

// ProbeInput is the input of backups.destination.probe.
type ProbeInput struct {
	Target controller.Target `json:"target"`
	Secret string            `json:"secret" secret:"true"`
}

func probeActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineInternalRead[ProbeInput, controller.ProbeResult](core.ActionSpec{
			Name: ID + ".destination.probe", Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin, AdminRecord: true,
			Summary: "Check that restic reaches a destination with its credentials, at a probe path no repository uses; writes nothing.",
		}, probe),
	}
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("backups: random bytes: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// probe runs restic cat config at a new path below the destination, with a
// random password: restic answering that no repository is there proves it
// reached the destination with the credentials.
func probe(ctx context.Context, env core.Env, in ProbeInput) (core.Revealed[controller.ProbeResult], error) {
	if err := in.Target.Check(); err != nil {
		return core.Revealed[controller.ProbeResult]{}, err
	}
	base := in.Target.Base()
	if base == "" || in.Secret == "" {
		return core.Revealed[controller.ProbeResult]{}, errcode.New(errcode.InvalidInput, "the destination and its secret are required")
	}
	name, err := randomHex(8)
	if err != nil {
		return core.Revealed[controller.ProbeResult]{}, err
	}
	password, err := randomHex(16)
	if err != nil {
		return core.Revealed[controller.ProbeResult]{}, err
	}
	// Another call's download, which this one waits for, counts too.
	dctx, cancel := context.WithTimeout(ctx, platform.ToolDownloadTimeout)
	defer cancel()
	rc, err := newResticCtx(dctx, env, in.Target, base+"/.darkpanel-probe-"+name, password, in.Secret)
	if err != nil {
		return core.Revealed[controller.ProbeResult]{}, err
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	_, err = resticRun(pctx, rc, "cat", "config", "--no-lock")
	res, err := probeResult(err, pctx.Err() != nil)
	if err != nil {
		return core.Revealed[controller.ProbeResult]{}, err
	}
	return core.Revealed[controller.ProbeResult]{Identity: "reachability of " + base, Value: res}, nil
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// probeResult classes the probe's restic outcome. Exit 10 is the one answer
// that proves the destination was reached: "unable to open config file" and
// the location, whose text may hold anything, come with other failures too.
// restic also tries a refused key again until the time is up, so what it
// printed until then is classed as well.
func probeResult(err error, timedOut bool) (controller.ProbeResult, error) {
	var x *resticExit
	var cut *resticCut
	var stderr string
	switch {
	case err == nil:
		return controller.ProbeResult{Result: controller.ProbeReachable}, nil
	case errors.As(err, &x):
		stderr = x.output()
	case !timedOut:
		return controller.ProbeResult{}, err
	case errors.As(err, &cut):
		stderr = cut.Stderr
	default:
		return controller.ProbeResult{Result: controller.ProbeUnreachable,
			Detail: fmt.Sprintf("restic had no answer within %s", core.InWords(probeTimeout))}, nil
	}
	s := strings.ToLower(stderr)
	detail := strings.TrimSpace(stderr)
	if len(detail) > probeDetailMax {
		detail = strings.ToValidUTF8(detail[:probeDetailMax], "")
	}
	switch {
	case x != nil && x.Code == resticNoRepo, strings.Contains(s, "repository does not exist"):
		return controller.ProbeResult{Result: controller.ProbeReachable}, nil
	case containsAny(s, "host key verification failed", "remote host identification has changed"):
		return controller.ProbeResult{Result: controller.ProbeHostKeyMismatch, Detail: detail}, nil
	case containsAny(s, "access denied", "accessdenied", "unauthorized", "permission denied", "bad_auth_token",
		"invalidaccesskeyid", "access key id you provided does not exist",
		"signaturedoesnotmatch", "signature we calculated does not match"):
		return controller.ProbeResult{Result: controller.ProbeUnauthorised, Detail: detail}, nil
	}
	return controller.ProbeResult{Result: controller.ProbeUnreachable, Detail: detail}, nil
}
