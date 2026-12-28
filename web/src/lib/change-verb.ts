// What an action that takes something away calls it, by the last word of its name. None says
// Cancel, which stands on the button beside it.
const LOSES: Partial<Record<string, string>> = {
  "cancel-invite": "Remove invite",
  delete: "Delete",
  disconnect: "Disconnect",
  drop: "Drop",
  forget: "Forget",
  "forget-tailnet-device": "Forget",
  inplace: "Restore",
  prune: "Prune",
  remove: "Remove",
  revoke: "Revoke",
  "rollout-cancel": "Stop rollout",
  uninstall: "Uninstall",
}

// These differ from what the last word says.
const NAMED: Partial<Record<string, { label: string; destructive: boolean }>> = {
  "core.module.disable": { label: "Turn off", destructive: true },
  "docker.registry.logout": { label: "Remove", destructive: true },
  "fail2ban.ban.remove": { label: "Unban", destructive: false },
  "headscale.server.unpublish": { label: "Stop publishing", destructive: true },
  "npm.admin.unexpose": { label: "Stop publishing", destructive: true },
  "tailscale.node.logout": { label: "Log out", destructive: true },
  "wireguard.host.clear": { label: "Remove", destructive: true },
}

// verbOf is the verb on the button that applies action, and whether it takes something away.
export function verbOf(action: string): { label: string; destructive: boolean } {
  const label = LOSES[action.slice(action.lastIndexOf(".") + 1)]
  return NAMED[action] ?? { label: label ?? "Apply", destructive: label !== undefined }
}
