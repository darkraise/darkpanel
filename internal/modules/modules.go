// Package modules lists the compiled-in modules. Adding a module adds one
// line to All and changes nothing else in the core (R5).
package modules

import (
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/baseline"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare"
	"github.com/darkraise/darkpanel/internal/modules/console"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/modules/derp"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/fail2ban"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/headscale"
	"github.com/darkraise/darkpanel/internal/modules/hostinfo"
	"github.com/darkraise/darkpanel/internal/modules/jobs"
	"github.com/darkraise/darkpanel/internal/modules/metrics"
	"github.com/darkraise/darkpanel/internal/modules/monitors"
	"github.com/darkraise/darkpanel/internal/modules/notify"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/modules/panel"
	"github.com/darkraise/darkpanel/internal/modules/services"
	"github.com/darkraise/darkpanel/internal/modules/stacks"
	"github.com/darkraise/darkpanel/internal/modules/system"
	"github.com/darkraise/darkpanel/internal/modules/tailnet"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
	"github.com/darkraise/darkpanel/internal/modules/tuning"
	"github.com/darkraise/darkpanel/internal/modules/users"
	"github.com/darkraise/darkpanel/internal/modules/wireguard"
)

// All returns every compiled-in module in registration order. tuning,
// last, is given the others: it lists the sysctl keys they declare.
func All() []core.Module {
	others := []core.Module{
		hostinfo.Module(),
		firewall.Module(),
		docker.Module(),
		tailscale.Module(),
		tailnet.Module(),
		derp.Module(),
		headscale.Module(),
		wireguard.Module(),
		npm.Module(),
		cloudflare.Module(),
		panel.Module(),
		system.Module(),
		notify.Module(),
		metrics.Module(),
		services.Module(),
		users.Module(),
		fail2ban.Module(),
		console.Module(),
		jobs.Module(),
		backups.Module(),
		databases.Module(backups.PlansOf),
		stacks.Module(),
		monitors.Module(),
		baseline.Module(),
	}
	return append(others, tuning.Module(others...))
}
