package backups

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

const (
	// probeTimeout bounds the probe's restic call, which retries an
	// unreachable endpoint for longer than the read may take.
	probeTimeout   = 20 * time.Second
	probeDetailMax = 300
)

// ProbeInput is the input of backups.destination.probe.
type ProbeInput struct {
	Target controller.Target `json:"target"`
	Secret string            `json:"secret" secret:"true"`
}

func probeActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineInternalRead[ProbeInput, controller.ProbeResult](core.ActionSpec{
			Name: ID + ".destination.probe", Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin,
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
	rc, err := newResticCtx(ctx, env, in.Target, base+"/.darkpanel-probe-"+name, password, in.Secret)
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

// probeResult classes the probe's restic outcome. A denial is checked
// before a missing repository, which restic reports alongside it.
func probeResult(err error, timedOut bool) (controller.ProbeResult, error) {
	var x *resticExit
	switch {
	case err == nil:
		return controller.ProbeResult{Result: controller.ProbeReachable}, nil
	case timedOut:
		return controller.ProbeResult{Result: controller.ProbeUnreachable,
			Detail: fmt.Sprintf("restic had no answer within %s", probeTimeout)}, nil
	case !errors.As(err, &x):
		return controller.ProbeResult{}, err
	}
	s := strings.ToLower(x.Stderr)
	detail := strings.TrimSpace(x.Stderr)
	if len(detail) > probeDetailMax {
		detail = strings.ToValidUTF8(detail[:probeDetailMax], "")
	}
	switch {
	case containsAny(s, "host key verification failed", "remote host identification has changed"):
		return controller.ProbeResult{Result: controller.ProbeHostKeyMismatch, Detail: detail}, nil
	case containsAny(s, "access denied", "accessdenied", "403", "401 ", "unauthorized", "invalidaccesskeyid",
		"signaturedoesnotmatch", "bad_auth_token", "permission denied (publickey"):
		return controller.ProbeResult{Result: controller.ProbeUnauthorised, Detail: detail}, nil
	case containsAny(s, "dial tcp", "i/o timeout", "no such host", "connection refused", "connection timed out",
		"could not resolve hostname", "network is unreachable", "no route to host"):
		return controller.ProbeResult{Result: controller.ProbeUnreachable, Detail: detail}, nil
	case x.Code == resticNoRepo || containsAny(s, "unable to open config file", "is there a repository at the following location?",
		"repository does not exist"):
		return controller.ProbeResult{Result: controller.ProbeReachable}, nil
	}
	return controller.ProbeResult{Result: controller.ProbeUnreachable, Detail: detail}, nil
}
