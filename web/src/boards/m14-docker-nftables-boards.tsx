import type { ReactNode } from "react"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { DialogFooter } from "darkraise-ui/components/dialog"
import { ApiError } from "@/api/client"
import type { Host, Scope } from "@/api/types"
import { ReadState } from "@/components/section"
import type { Read } from "@/lib/use-failure"
import { Guide, GUIDE_DESCRIPTION, GUIDE_TITLE } from "@/modules/firewall/docker-backend-dialog"
import { guideTo } from "@/modules/firewall/docker-backend"
import { DockerCard } from "@/modules/firewall/docker-panel"
import { ExposureTable } from "@/modules/firewall/exposure-page"
import { dockerStates, fwExposure, fwStatus, type DockerState } from "@/modules/firewall/fixtures"
import { KeepIptables } from "@/modules/firewall/keep-iptables"
import type { BackendName, DockerStatus } from "@/modules/firewall/types"
import { PortsNote } from "@/modules/npm/instance-panel"
import { DockerUninstall } from "@/modules/system/docker-uninstall"
import { HostScope } from "@/session/can"
import { Boards, Bubble, DialogFrame, PAGE, type Views } from "./frames"

// The boards of Docker's firewall backend: the integration's card and its guide in every
// state, and what other pages say of a Docker on nftables, fed by the fixtures.

const nothing = () => undefined

const loading: Read = { error: null, errorUpdatedAt: 0, isPending: true, isFetching: true, isLoadingError: false, isRefetchError: false, refetch: async () => ({ isError: false }) }
const failed: Read = { ...loading, error: new ApiError(503, "host.offline", "The host is offline"), errorUpdatedAt: 1, isPending: false, isFetching: false, isLoadingError: true }
const stale: Read = { ...failed, isLoadingError: false, isRefetchError: true }

function Integration({ docker, read, scope = "admin", ufwOn = true }: { docker?: DockerStatus; read?: Read; scope?: Scope; ufwOn?: boolean }) {
  return (
    <HostScope value={scope}>
      <div className={PAGE}>
        {read !== undefined && <ReadState what="the Docker integration" read={read} />}
        {docker !== undefined && <DockerCard hostId="h1" docker={docker} ufwOn={ufwOn} onPlan={nothing} onGuide={nothing} />}
      </div>
    </HostScope>
  )
}

function Dialog({ children }: { children: ReactNode }) {
  return (
    <DialogFrame title={GUIDE_TITLE} description={GUIDE_DESCRIPTION}>
      {children}
      <DialogFooter>
        <Button variant="outline">Close</Button>
      </DialogFooter>
    </DialogFrame>
  )
}

function GuideOf({ docker, to = guideTo(docker)!, ufwOn = true, scope = "admin" }: { docker: DockerStatus; to?: BackendName; ufwOn?: boolean; scope?: Scope }) {
  return (
    <HostScope value={scope}>
      <Dialog>
        <Guide hostId="h1" docker={docker} backend={docker.backend!} ufwOn={ufwOn} target={to} onPrepare={nothing} />
      </Dialog>
    </HostScope>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className={PAGE}>
      <Card>
        <CardHeader>
          <CardTitle>{title}</CardTitle>
        </CardHeader>
        <CardContent>{children}</CardContent>
      </Card>
    </div>
  )
}

const npm = (docker: DockerStatus, active = true) => (
  <Section title="Nginx Proxy Manager">
    <PortsNote hostId="h1" integration={false} firewall={false} docker={docker} status={fwStatus({ active })} />
  </Section>
)

const host: Host = { id: "h1", name: "web-1", hostname: "web-1", online: true, agentVersion: "", lastSeenAt: null, modules: [] } as unknown as Host

const uninstall = (whenOff: "open" | "some" | "closed" | "unknown") => (
  <Section title="Docker Engine">
    <DockerUninstall host={host} docker={{ state: "docker-ce", running: true }} integrationOn whenOff={whenOff} />
  </Section>
)

const card = (state: DockerState, heading: string): [string, ReactNode] => [heading, <Integration docker={dockerStates[state]} />]

const { nextNftables, prepared, nftables, nftablesClosed, unsupported } = dockerStates
const changing: DockerStatus = { ...nftablesClosed, backend: { ...nftablesClosed.backend!, table: "loaded" }, issues: [] }

const BOARDS: Record<string, Views> = {
  iptables: {
    pinned: card("pinned", "On iptables: kept by Darkpanel"),
    pinnedByOther: card("pinnedByOther", "On iptables: kept by somebody else"),
    pinBlocked: card("pinBlocked", "On iptables: cannot be kept"),
    unpinned: card("unpinned", "On iptables: nothing keeps it"),
    off: card("off", "On iptables: the integration is off"),
    oldDocker: card("oldDocker", "On iptables: an old Docker"),
    foreignTable: card("foreignTable", "On iptables: beside a foreign table"),
    twice: card("twice", "On iptables: the backend is set twice"),
    otherFile: card("otherFile", "On iptables: Docker reads another file"),
    nextNftablesOff: card("nextNftablesOff", "Nftables next: the integration is off"),
    nextNftables: card("nextNftables", "Nftables next: not prepared"),
    nextAgainst: card("nextAgainst", "Nftables next: the host should not move"),
    offAtBoot: card("offAtBoot", "Nftables next: a later file turns forwarding off"),
    nextNotAtBoot: card("nextNotAtBoot", "Nftables next: the table is not loaded at boot"),
    prepared: card("prepared", "Nftables next: prepared"),
  },
  nftables: {
    settled: card("nftables", "On nftables: Darkpanel decides"),
    closed: card("nftablesClosed", "On nftables: the table is missing"),
    blocked: card("nftablesBlocked", "On nftables: a repair is refused"),
    off: card("nftablesOff", "On nftables: the integration is off, ports closed"),
    some: card("nftablesSome", "On nftables: the integration is off, some ports open"),
    past: card("nftablesPast", "On nftables: UFW is off, some ports open"),
    unknown: card("nftablesUnknown", "On nftables: some ports cannot be judged"),
    open: card("nftablesOpen", "On nftables: the integration is off, ports open"),
    denied: card("denied", "On nftables: manual rules"),
    unsupported: card("unsupported", "On nftables: not supported"),
    nextIptables: card("nextIptables", "Iptables next: Darkpanel follows"),
    nextIptablesOff: card("nextIptablesOff", "Iptables next: the integration is off"),
  },
  card: {
    loading: ["Card: loading", <Integration read={loading} />],
    failed: ["Card: the read failed", <Integration read={failed} />],
    stale: ["Card: a later read failed", <Integration read={stale} docker={nftables} />],
    missing: card("missing", "Card: no Docker"),
    notForwarding: card("notForwarding", "Card: Docker does not start without forwarding"),
    notStarting: card("notStarting", "Card: Docker does not start with two settings"),
    oldAgent: card("oldAgent", "Card: an older agent"),
    viewer: ["Card: a viewer", <Integration docker={nextNftables} scope="read" />],
    tips: [
      "Card: what the tips say",
      <>
        <Bubble>Turn on UFW and the integration before Docker starts.</Bubble>
        <Bubble>{dockerStates.offAtBoot.issues?.[0]?.detail}</Bubble>
      </>,
    ],
    worst: card("worst", "Card: the worst case"),
  },
  guide: {
    lacking: ["Guide: to nftables", <GuideOf docker={nextNftables} />],
    offAtBoot: ["Guide: a later file turns forwarding off", <GuideOf docker={dockerStates.offAtBoot} />],
    otherFile: ["Guide: Docker reads another file", <GuideOf docker={dockerStates.otherFile} />],
    notAtBoot: ["Guide: the table is not loaded at boot", <GuideOf docker={dockerStates.nextNotAtBoot} to="nftables" />],
    prepared: ["Guide: prepared", <GuideOf docker={prepared} />],
    silent: ["Guide: Docker does not answer after the restart", <GuideOf docker={{ ...prepared, available: false }} to="nftables" />],
    changing: ["Guide: Darkpanel changes its rules", <GuideOf docker={changing} to="nftables" />],
    done: ["Guide: on nftables", <GuideOf docker={nftables} to="nftables" />],
    back: ["Guide: back to iptables", <GuideOf docker={nftables} />],
    notStarting: ["Guide: Docker does not start", <GuideOf docker={dockerStates.notStarting} />],
    off: ["Guide: the integration is off", <GuideOf docker={dockerStates.off} />],
    ufwOff: ["Guide: UFW is off", <GuideOf docker={dockerStates.pinned} ufwOn={false} />],
    oldDocker: ["Guide: an old Docker", <GuideOf docker={dockerStates.oldDocker} />],
    foreignTable: ["Guide: beside a foreign table", <GuideOf docker={dockerStates.foreignTable} />],
    named: ["Guide: named on a host that should not move", <GuideOf docker={dockerStates.nextAgainst} />],
    wayOut: ["Guide: the way out of an unsupported host", <GuideOf docker={{ ...unsupported, enabled: false }} />],
    viewer: ["Guide: a viewer", <GuideOf docker={nextNftables} scope="read" />],
  },
  others: {
    npmClosed: ["Elsewhere: Nginx Proxy Manager, ports closed", npm(dockerStates.nftablesOff)],
    npmSome: ["Elsewhere: Nginx Proxy Manager, some ports open", npm(dockerStates.nftablesSome)],
    npmUnknown: ["Elsewhere: Nginx Proxy Manager, ports that cannot be judged", npm({ ...dockerStates.nftablesUnknown, enabled: false })],
    npmOpen: ["Elsewhere: Nginx Proxy Manager, ports open", npm(dockerStates.nftablesOpen)],
    npmUfwOff: ["Elsewhere: Nginx Proxy Manager, UFW off", npm(dockerStates.nftablesOpen, false)],
    exposure: [
      "Elsewhere: the exposure of a host that cannot be judged",
      <Section title="Exposure">
        <ExposureTable
          view={fwExposure({
            rows: [],
            unsupported: ["nftables table inet mine has a base chain with rules"],
            notes: ["the host is an unsupported configuration, so no verdict is computed: nftables table inet mine has a base chain with rules"],
          })}
        />
      </Section>,
    ],
    install: [
      "Elsewhere: the box of the install",
      <Section title="Install Docker on web-1">
        <KeepIptables checked onChange={nothing} />
      </Section>,
    ],
    uninstallClosed: ["Elsewhere: removing Docker closes ports", uninstall("closed")],
    uninstallSome: ["Elsewhere: removing Docker closes ports without a rule", uninstall("some")],
    uninstallUnknown: ["Elsewhere: removing Docker, ports that cannot be judged", uninstall("unknown")],
    uninstallOpen: ["Elsewhere: removing Docker leaves ports open", uninstall("open")],
  },
}

export function M14DockerBoards() {
  return <Boards name="m14-docker" title="Docker's firewall backend" boards={BOARDS} />
}
