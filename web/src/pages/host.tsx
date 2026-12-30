import { Fragment, Suspense, useState } from "react"
import { useParams } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { ChevronLeft, ChevronRight, Lock, Puzzle, Server } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Spinner } from "darkraise-ui/components/spinner"
import { HOSTS_QUERY_KEY, listHosts } from "@/api/client"
import type { Host } from "@/api/types"
import { NoHosts } from "@/components/no-hosts"
import { PageNotFound } from "@/components/page-not-found"
import { ReadState } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { SectionHeader } from "@/components/visual/section-header"
import { SkeletonTiles } from "@/components/visual/skeleton-tiles"
import { usePageTitle } from "@/lib/page-title"
import { useSeenHosts } from "@/lib/seen-hosts"
import { useTabStrip } from "@/lib/tab-strip"
import { useRecheck } from "@/lib/use-recheck"
import { WhenOff } from "@/lib/when-off"
import { HostScope, canOnHost, isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"
import { hostTabs, moduleRegistry, moduleView, type ModuleView } from "@/modules/registry"
import { ModuleOff, TurnOff } from "@/modules/module-off"
import { AdapterLink } from "@/router/adapter-link"
import { HostOverview } from "./host-overview"
import { hostStatus } from "./host-status"

function hostTitle(loaded: boolean, name: string | undefined, moduleId: string | undefined): string {
  if (!loaded) return "Host"
  if (name === undefined) return "Host not found"
  if (moduleId === undefined) return name
  const label = moduleRegistry.find((m) => m.id === moduleId)?.label ?? moduleId
  return `${name} · ${label}`
}

function ModuleBody({ view, host, ended }: { view: ModuleView; host: Host; ended: string | null }) {
  switch (view.kind) {
    case "not-enabled":
      return (
        <div data-testid="state-disabled">
          <Empty icon={Puzzle} title="Module not enabled" description="This module is not enabled on this host." heading="Module" />
        </div>
      )
    case "off":
      return <ModuleOff host={host} entry={view.entry} ended={ended} />
    case "unreported": {
      const Unreported = view.entry.unreported
      return (
        <>
          <h2 className="sr-only">{view.entry.label}</h2>
          <Suspense fallback={<Spinner aria-label="Loading the module" />}>
            <Unreported host={host} />
          </Suspense>
        </>
      )
    }
    case "unavailable": {
      const Unavailable = view.entry.unavailable
      if (Unavailable !== undefined) {
        return (
          <Suspense fallback={<Spinner aria-label="Loading the module" />}>
            <Unavailable host={host} reason={view.reason} />
          </Suspense>
        )
      }
      const Icon = view.entry.icon
      return (
        <Alert variant="warning" role="status">
          <Icon aria-hidden="true" />
          <AlertTitle as="h2">{`${view.entry.label} is unavailable`}</AlertTitle>
          <AlertDescription>{view.reason}</AlertDescription>
        </Alert>
      )
    }
    case "pages": {
      const ModulePages = view.entry.routes
      return (
        <Suspense fallback={<Spinner aria-label="Loading the module" />}>
          <ModulePages hostId={host.id} />
        </Suspense>
      )
    }
  }
}

function ModuleTab({ view, host }: { view: ModuleView; host: Host }) {
  const [ended, setEnded] = useState<string | null>(null)
  return (
    <WhenOff value={setEnded}>
      <ModuleBody view={view} host={host} ended={ended} />
    </WhenOff>
  )
}

// A module whose pages need more than the host's scope: only admin pages
// exist above operate, so this is the deep link the navigation never offers.
function OnlyAdmins() {
  return <Empty icon={Lock} title="Only admins can see this page." heading="No access" />
}

type Tab = { label: string; value: string; href: string }

function HostHeader({ host, tabs, open }: { host: Host; tabs: Tab[]; open: string }) {
  // Another host can have more tabs or fewer.
  const strip = useTabStrip<HTMLElement>(`${host.id} ${open}`)
  const scroll = (share: number) => strip.current?.scrollBy({ left: strip.current.clientWidth * share })
  return (
    <div className="dr-page-header">
      <SectionHeader level={1} icon={Server} title={host.name} status={hostStatus(host)} breadcrumbs={[{ label: "Hosts", to: "/" }]} />
      <div className="group flex min-w-0 items-end">
        <Button
          variant="ghost"
          size="icon"
          aria-label="Earlier sections"
          className="hidden shrink-0 group-has-[[data-overflow-start]]:inline-flex"
          onClick={() => scroll(-0.8)}
        >
          <ChevronLeft aria-hidden />
        </Button>
        <nav ref={strip} aria-label="Page sections" className="dr-page-header-tabs dr-scroll-edges min-w-0 flex-1 overflow-x-auto">
          {tabs.map((tab) => (
            <AdapterLink key={tab.value} to={tab.href} className="dr-page-header-tab shrink-0 whitespace-nowrap" activeClassName="active">
              {tab.label}
            </AdapterLink>
          ))}
        </nav>
        {/* The strip can end between two tabs, where its fade shows nothing. */}
        <Button
          variant="ghost"
          size="icon"
          aria-label="More sections"
          className="hidden shrink-0 group-has-[[data-overflow-end]]:inline-flex"
          onClick={() => scroll(0.8)}
        >
          <ChevronRight aria-hidden />
        </Button>
      </div>
    </div>
  )
}

function HostLoading() {
  return (
    <div className="flex flex-col gap-4">
      <SectionHeader level={1} icon={Server} title="Host" status={{ status: "off", label: "Loading" }} />
      <SkeletonTiles count={4} label="Loading the host" />
      <SkeletonTiles count={4} />
    </div>
  )
}

export function HostPage() {
  const { session } = useSession()
  const { hostId = "", moduleId } = useParams()
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const { none } = useSeenHosts()
  const host = hosts.data?.hosts.find((h) => h.id === hostId)
  useRecheck(host)
  usePageTitle(hostTitle(hosts.data !== undefined, host?.name, moduleId))

  if (none) {
    return (
      <div className="flex flex-col gap-4">
        <SectionHeader level={1} icon={Server} title="Host" />
        <NoHosts />
      </div>
    )
  }
  const state = <ReadState what="the host" read={hosts} loading={<HostLoading />} />
  if (hosts.data === undefined) return state
  if (host === undefined) {
    return (
      <>
        {state}
        <PageNotFound icon={Server} title="Host not found" description={`No host has the id ${hostId}.`} />
      </>
    )
  }

  const base = `/hosts/${encodeURIComponent(host.id)}`
  const tabs: Tab[] = [
    { label: "Overview", value: "overview", href: base },
    ...hostTabs(moduleRegistry, host, session).map((m) => ({ label: m.label, value: m.id, href: `${base}/${m.id}` })),
  ]
  const header = <HostHeader host={host} tabs={tabs} open={moduleId ?? "overview"} />
  const scope = isAdmin(session) ? "admin" : host.scope
  const entry = moduleRegistry.find((m) => m.id === moduleId)

  let body
  if (moduleId === undefined) body = <HostOverview host={host} />
  else if (entry !== undefined && !canOnHost(host, entry.scope ?? "read", session)) body = <OnlyAdmins />
  else {
    const view = moduleView(moduleRegistry, host, moduleId)
    body = (
      <>
        <ModuleTab view={view} host={host} />
        {scope === "admin" && entry?.off !== undefined && (
          <TurnOff host={host} entry={{ ...entry, off: entry.off }} on={view.kind === "pages" || view.kind === "unavailable"} />
        )}
      </>
    )
  }
  return (
    <HostScope value={scope}>
      {header}
      {host.isLocal && !isAdmin(session) && (
        <p className="mb-4 text-sm text-muted-foreground">This is the controller's own host: members can only look here.</p>
      )}
      {state}
      {/* Kept over a switch, an open terminal, dialog or draft of one host would act on the next. */}
      <Fragment key={`${host.id}/${moduleId ?? ""}`}>{body}</Fragment>
    </HostScope>
  )
}
