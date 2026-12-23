package firewall

import (
	"context"
	"errors"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
)

// BareExposure is firewall.exposure for a host where the module does not
// answer, because UFW is missing or the module is off. No program it runs
// makes the kernel load a module.
func BareExposure(ctx context.Context, env core.Env) (ExposureView, error) {
	f := productionFW()
	f.d.readLoaded = loaded.Reader{Bare: true}.Read
	return f.bareExposure(ctx, env)
}

func (f fw) bareExposure(ctx context.Context, env core.Env) (ExposureView, error) {
	cur, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return ExposureView{}, fmt.Errorf("firewall: exposure: %w", err)
	}
	cfg, installed, err := f.bareConfig()
	if err != nil {
		return ExposureView{}, fmt.Errorf("firewall: exposure: %w", err)
	}
	ufw := ufwMissing
	if installed {
		ufw = ufwWord(cfg, cur)
	}
	// The stored settings belong to a module that does not run.
	docker := dockerState{cfg: dockerConfig{Settings: dockerfw.DefaultSettings()}}
	return f.exposureOf(ctx, env, exposureInput{cfg: cfg, cur: cur, st: docker}, ufw)
}

// bareConfig is UFW's configuration, empty without the program or one of the
// two files it cannot start without: a removed package leaves its files.
func (f fw) bareConfig() (cfg fwstate.Config, installed bool, err error) {
	for _, p := range []string{ufwPath, "/etc/ufw/ufw.conf", "/etc/default/ufw"} {
		var missing missingFile
		if errors.As(f.regular(p), &missing) {
			return fwstate.Config{}, false, nil
		}
	}
	cfg, err = f.d.readConfig(f.d.root)
	return cfg, true, err
}
