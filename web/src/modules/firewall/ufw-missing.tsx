import { Link } from "react-router"
import { BrickWall } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import type { Host } from "@/api/types"
import { isNotInstalled } from "@/lib/not-installed"
import { useCanOnHost } from "@/session/can"

// PackagesLink leads to where the host's packages are installed.
export function PackagesLink({ host }: { host: Host }) {
  const operate = useCanOnHost("operate")
  if (!operate || !host.modules.some((m) => m.id === "system" && m.enabled && m.available)) return null
  return (
    <Button asChild variant="outline" size="sm">
      <Link to={`/hosts/${encodeURIComponent(host.id)}/system/packages`}>Open packages</Link>
    </Button>
  )
}

// FirewallUnavailable is the Firewall tab of a host whose UFW is missing or cannot
// be used.
export function FirewallUnavailable({ host, reason }: { host: Host; reason: string }) {
  const missing = isNotInstalled(reason)
  return (
    <>
      <h2 className="sr-only">Firewall</h2>
      <EmptyState
        icon={<BrickWall aria-hidden />}
        title={missing ? "UFW is not installed" : "Firewall is unavailable on this host"}
        description={missing ? "Darkpanel manages a host's firewall with UFW. Install the package ufw to use this tab." : reason}
        action={missing ? <PackagesLink host={host} /> : undefined}
      />
    </>
  )
}
