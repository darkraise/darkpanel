// isNotInstalled tells whether a module is unavailable for want of its program
// alone. The agent then says "install UFW: /usr/sbin/ufw is missing".
export const isNotInstalled = (reason: string | null) => reason !== null && /^install \S+: \S+ is missing$/.test(reason)

// tailscaleState tells the hosts apart whose agent answered tailscale.unavailable
// with detail. An older agent sends the title alone and does not say which it is.
export function tailscaleState(detail: string): "missing" | "stopped" | "unknown" {
  if (detail === "Tailscale is not installed on this host") return "missing"
  return detail === "Tailscale unavailable" ? "unknown" : "stopped"
}
