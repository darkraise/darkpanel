import { useState } from "react"
import { BrickWall } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import type { Host } from "@/api/types"
import { Empty, NotInstalled } from "@/components/visual/empty"
import { SectionHeader } from "@/components/visual/section-header"
import { isNotInstalled } from "@/lib/not-installed"
import { SystemChange, type PendingChange } from "@/modules/system/system-change"
import { useCanOnHost } from "@/session/can"

const INSTALL: PendingChange = { action: "system.packages.install", title: "Install UFW", input: { names: ["ufw"] }, done: "UFW installed" }

// InstallUfw installs the package, which does not turn the firewall on.
export function InstallUfw({ host }: { host: Host }) {
  const operate = useCanOnHost("operate")
  const [pending, setPending] = useState<PendingChange | null>(null)
  if (!operate || !host.modules.some((m) => m.id === "system" && m.enabled && m.available)) return null
  return (
    <>
      <Button onClick={() => setPending(INSTALL)}>Install UFW</Button>
      <SystemChange hostId={host.id} pending={pending} onClose={() => setPending(null)} />
    </>
  )
}

// FirewallUnavailable is the Firewall tab of a host whose UFW is missing or cannot
// be used.
export function FirewallUnavailable({ host, reason }: { host: Host; reason: string }) {
  const missing = isNotInstalled(reason)
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader icon={BrickWall} title="Firewall" status={{ status: "off", label: missing ? "Not installed" : "Unavailable" }} />
      {missing ? (
        <NotInstalled icon={BrickWall} name="UFW" description="Darkpanel manages a host's firewall with it. Installing it does not turn it on." action={<InstallUfw host={host} />} />
      ) : (
        <Empty icon={BrickWall} title="Firewall is unavailable on this host" description={reason} />
      )}
    </div>
  )
}
