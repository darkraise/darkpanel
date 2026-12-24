package cli

import (
	"strings"

	"github.com/spf13/cobra"
)

// groupTexts say what the commands of a module, or of a noun of the core, are
// for. TestEveryCommandGroupSaysWhatItIsFor in cmd/darkpanel fails for
// one that lacks a text.
var groupTexts = map[string]string{ //nolint:gosec // G101: help texts, not credentials
	"audit":         "Read the audit log",
	"auth":          "Sign-in through OpenID Connect and Tailscale",
	"backups":       "Back up databases, volumes and folders of a host, and restore them",
	"baseline":      "Read the security check of the hosts and accept its findings",
	"cloudflare":    "Cloudflare account, DNS records, tunnels and the names they publish",
	"databases":     "PostgreSQL and MySQL instances on a host, their databases and users",
	"derp":          "Relay servers of your own for Tailscale (DERP)",
	"docker":        "Containers, images, networks, volumes and Compose projects of a host",
	"fail2ban":      "Fail2ban on a host: its settings, jails and bans",
	"firewall":      "UFW on a host, and which container ports are reachable from outside",
	"group":         "Host groups, which grants, alert rules and notifications name",
	"headscale":     "Headscale, a Tailscale control server of your own",
	"host":          "The hosts of this controller: add, enroll, revoke and delete them",
	"hostinfo":      "Read a host's system, load, disks and addresses",
	"jobs":          "Commands that a host runs on a schedule",
	"metrics":       "Read figures over time and manage alert rules",
	"module":        "Turn Darkpanel's modules on and off on a host",
	"monitors":      "Watch websites, ports and certificates from a host",
	"notify":        "Channels that messages go to, such as ntfy, email or a webhook",
	"npm":           "Nginx Proxy Manager on a host, and the names it publishes",
	"panel":         "Publish this web interface under a public name",
	"services":      "systemd units of a host and its journal",
	"stacks":        "Compose projects that Darkpanel deploys to a host",
	"tailnet":       "Tailscale account: its devices, keys and access policy",
	"tailnetdevice": "Tailscale devices that sign you in to Darkpanel without a code",
	"tailscale":     "Tailscale on a host: install it, join and set it up",
	"token":         "Your API tokens for the CLI and scripts",
	"tuning":        "Swap and kernel settings of a host",
	"user":          "Darkpanel's own users, who sign in to it",
	"users":         "Linux accounts of a host: passwords, sudo, SSH keys and the SSH server",
	"wireguard":     "WireGuard networks between hosts and other devices",
}

// describeGroups gives every group under root without a text of its own one:
// its entry in groupTexts, else the names of its commands, which tell docker
// container and docker containers apart.
func describeGroups(root *cobra.Command) {
	for _, c := range root.Commands() {
		if !c.HasSubCommands() {
			continue
		}
		describeGroups(c)
		if c.Short != "" {
			continue
		}
		if text := groupTexts[c.Name()]; text != "" && !root.HasParent() {
			c.Short = text
			continue
		}
		subs := c.Commands()
		if len(subs) == 1 {
			c.Short = subs[0].Name() + ": " + subs[0].Short
			continue
		}
		var names []string
		for _, s := range subs {
			names = append(names, s.Name())
		}
		c.Short = strings.Join(names, ", ")
	}
}
