// isNotInstalled tells whether the firewall is unavailable for want of UFW alone. An
// older agent says "install UFW: /usr/sbin/ufw is missing". What an agent says now is
// in internal/core/coretest/missing-programs.json, to which its tests hold it.
export const isNotInstalled = (reason: string | null) => reason !== null && /^(UFW is not installed \(|install UFW: \S+ is missing$)/.test(reason)

// absence is what to call a module whose program the host lacks, or null when the
// module is unavailable for another reason. A stopped Docker can lack its socket too.
export function absence(reason: string | null): string | null {
  if (isNotInstalled(reason)) return "Not installed"
  return reason !== null && /^docker: the Docker socket \S+ is missing;/.test(reason) ? "Not installed or not running" : null
}

// tailscaleState tells the hosts apart whose agent answered tailscale.unavailable
// with detail. An older agent sends the title alone and does not say which it is.
export function tailscaleState(detail: string): "missing" | "stopped" | "unknown" {
  if (detail === "Tailscale is not installed on this host") return "missing"
  return detail === "Tailscale unavailable" ? "unknown" : "stopped"
}
