import { useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Download } from "lucide-react"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { HOSTS_QUERY_KEY, readResource } from "@/api/client"
import type { Host } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { StatusPill } from "@/components/visual/status-pill"
import { KeepIptables } from "@/modules/firewall/keep-iptables"
import { PinOutcome } from "@/modules/firewall/pin-outcome"
import { FIREWALL_MODULE, dockerQueryKey, statusQueryKey, type DockerStatus, type FirewallStatus } from "@/modules/firewall/types"
import { DockerUninstall } from "./docker-uninstall"
import { LastSeen, Tile, TileError, TileSkeleton } from "./tile"
import { SYSTEM_ACTION_VERSION, SYSTEM_MODULE, HOST_OFFLINE, type DockerState } from "./types"
import { useCanOnHost } from "@/session/can"

type Open = null | "install" | "update"

function dockerStatus(d: DockerState): { status: "ok" | "warn" | "error" | "off"; label: string } {
  if (d.state === "absent") return { status: "off", label: "Not installed" }
  if (d.state === "distro") return { status: "warn", label: "Distribution package" }
  return d.running ? { status: "ok", label: "Running" } : { status: "error", label: "Stopped" }
}

// DockerTile is the System overview's Docker Engine tile: its state and
// version, and the install (the same change as the Docker page's install
// panel), update and uninstall flows (UX-5, UX-6).
export function DockerTile({ host }: { host: Host }) {
  const [open, setOpen] = useState<Open>(null)
  const [uninstalling, setUninstalling] = useState(false)
  const [keep, setKeep] = useState(true)
  const offline = !host.online
  const client = useQueryClient()
  const refresh = () => {
    void client.invalidateQueries({ queryKey: ["resource", host.id] })
    void client.invalidateQueries({ queryKey: HOSTS_QUERY_KEY })
  }
  const firewallOn = host.modules.some((m) => m.id === FIREWALL_MODULE && m.enabled && m.available)
  const docker = useQuery({
    queryKey: ["resource", host.id, "system.docker"],
    queryFn: () => readResource<DockerState>(host.id, SYSTEM_MODULE, "docker"),
    enabled: host.online,
  })
  const ufw = useQuery({
    queryKey: statusQueryKey(host.id),
    queryFn: () => readResource<FirewallStatus>(host.id, FIREWALL_MODULE, "status"),
    enabled: host.online && firewallOn,
  })
  const integration = useQuery({
    queryKey: dockerQueryKey(host.id),
    queryFn: () => readResource<DockerStatus>(host.id, FIREWALL_MODULE, "docker"),
    enabled: host.online && firewallOn && (docker.data?.state === "docker-ce" || docker.data?.state === "absent"),
  })
  const admin = useCanOnHost("admin")
  const operate = useCanOnHost("operate")
  const flag = firewallOn && ufw.data?.active === true
  // An older agent refuses an install that names what it does not know.
  const pinnable = flag && integration.data?.backend !== undefined
  const d = docker.data
  // Without the integration's answer the install would leave the box out unseen.
  const unread = flag && d?.state === "absent" && integration.data === undefined && integration.isError

  let actions = null
  if (d?.state === "absent" && admin) {
    actions = (
      <Button size="sm" disabled={offline || (firewallOn && (ufw.isPending || ufw.isError || integration.isPending || unread))} onClick={() => setOpen("install")}>
        <Download aria-hidden />
        Install Docker
      </Button>
    )
  } else if (d?.state === "docker-ce" && operate) {
    actions = (
      <>
        <Button size="sm" disabled={offline || d.updateAvailable !== true} onClick={() => setOpen("update")}>
          Update
        </Button>
        <Button size="sm" variant="outline" disabled={offline || (firewallOn && (integration.isPending || integration.isError))} onClick={() => setUninstalling((u) => !u)}>
          {uninstalling ? "Cancel" : "Uninstall"}
        </Button>
      </>
    )
  }

  return (
    <Tile
      title="Docker Engine"
      greyed={offline}
      loading={docker.isPending && !offline}
      status={offline ? HOST_OFFLINE : d === undefined ? undefined : dockerStatus(d)}
      actions={actions}
    >
      {offline && <LastSeen host={host} />}
      {!offline && docker.isError && <TileError error={docker.error} onRetry={() => void docker.refetch()} />}
      {!offline && docker.isPending && <TileSkeleton />}
      {/* Without the firewall's answer the install cannot tell whether to turn
          the integration on, nor the uninstall whether to turn it off first. */}
      {!offline && firewallOn && d?.state === "absent" && ufw.isError && <TileError error={ufw.error} onRetry={() => void ufw.refetch()} />}
      {!offline && firewallOn && (unread || (d?.state === "docker-ce" && integration.isError)) && (
        <TileError error={integration.error} onRetry={() => void integration.refetch()} />
      )}
      {!offline && d?.state === "docker-ce" && (
        <>
          <span className="text-sm">
            docker-ce <span className="font-mono tabular-nums">{d.version ?? "—"}</span>
          </span>
          {d.updateAvailable && (
            <div>
              <StatusPill status="info" label="Update available" />
            </div>
          )}
          {uninstalling && !offline && <DockerUninstall host={host} docker={d} integrationOn={integration.data?.enabled === true} whenOff={integration.data?.backend?.whenOff} />}
        </>
      )}
      {!offline && d?.state === "distro" && (
        <span className="flex flex-wrap gap-2">
          {(d.conflicts ?? []).map((name) => (
            <Badge key={name} variant="warning-subtle">
              {name}
            </Badge>
          ))}
        </span>
      )}
      <ChangeDialog
        open={open === "install"}
        onOpenChange={(next) => {
          setOpen(next ? "install" : null)
          if (!next) refresh()
        }}
        title={`Install Docker on ${host.name}`}
        target={{ name: "system.docker.install", version: SYSTEM_ACTION_VERSION, revertible: flag, revertSeconds: 900, confirmLabel: "Keep" }}
        choices={pinnable && <KeepIptables checked={keep} onChange={setKeep} />}
        input={{ hostId: host.id, firewallIntegration: flag, ...(pinnable && keep && { pinBackend: true }) }}
        after={pinnable && keep && <PinOutcome hostId={host.id} />}
      />
      <ChangeDialog
        open={open === "update"}
        onOpenChange={(next) => {
          setOpen(next ? "update" : null)
          if (!next) refresh()
        }}
        title={`Update Docker on ${host.name}`}
        target={{ name: "system.docker.engine-update", version: SYSTEM_ACTION_VERSION, hostId: host.id, module: SYSTEM_MODULE }}
        input={{}}
      />
    </Tile>
  )
}
