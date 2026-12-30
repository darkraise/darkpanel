import { Suspense, useContext, useRef, useState } from "react"
import { Link, useParams } from "react-router"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "darkraise-ui/components/collapsible"
import { Spinner } from "darkraise-ui/components/spinner"
import { Box, ChevronRight, Play, RotateCw, Square } from "lucide-react"
import { ApiError, HOSTS_QUERY_KEY, errorMessage, listHosts, readAction, readResource } from "@/api/client"
import { CommandBlock } from "@/components/command-block"
import { ReadState } from "@/components/section"
import { Fact } from "@/components/visual/fact"
import { SectionHeader } from "@/components/visual/section-header"
import type { ModuleState } from "@/api/types"
import { isNotInstalled } from "@/lib/not-installed"
import { useFailure } from "@/lib/use-failure"
import { FIREWALL_MODULE, exposureQueryKey, type ExposureView } from "@/modules/firewall/types"
import { moduleRegistry } from "@/modules/registry"
import type { ContainerRef } from "@/modules/types"
import { FALLBACK_FOCUS, useFocusFallback, useHandOver } from "@/lib/return-focus"
import { DockerChange } from "./docker-change"
import { LogsPanel } from "./logs-panel"
import { HostScope, scopeAllows, useCanOnHost } from "@/session/can"
import { StatsPanel } from "./stats-panel"
import { DOCKER_ACTION_VERSION, WHILE_SHOWN, containerPill, hasProcess, type ContainerDetail, type ContainerHealth, type DockerPort } from "./types"

type RefPort = ContainerRef["ports"][number]

function plainName(name: string): string {
  return name.replace(/^\//, "")
}

function refPorts(ports: DockerPort[]): RefPort[] {
  const groups = new Map<string, RefPort>()
  for (const p of ports) {
    if (!p.publicPort) continue
    const protocol = p.proto === "udp" ? "udp" : "tcp"
    const key = `${p.privatePort}/${protocol}`
    let group = groups.get(key)
    if (group === undefined) {
      group = { privatePort: p.privatePort, protocol, bindings: [] }
      groups.set(key, group)
    }
    group.bindings.push({ hostIp: p.ip === undefined || p.ip === "" ? "0.0.0.0" : p.ip, hostPort: p.publicPort })
  }
  return [...groups.values()]
}

function containerRef(hostId: string, detail: ContainerDetail): ContainerRef {
  return {
    hostId,
    containerId: detail.id,
    name: plainName(detail.name),
    ...(detail.service === undefined || detail.service === "" ? {} : { composeService: detail.service }),
    ports: refPorts(detail.ports),
  }
}

function Definition({ rows }: { rows: [string, string | undefined][] }) {
  return (
    <div role="group" aria-label="Definition" className="flex flex-wrap gap-1">
      {rows.map(([label, value]) =>
        value === undefined || value === "" ? null : <Fact key={label} label={label} value={value} mono={label === "ID" || label === "Image"} />,
      )}
    </div>
  )
}

function ListSection({ title, items, empty }: { title: string; items: string[]; empty: string }) {
  return (
    <section aria-label={title} className="flex flex-col gap-1">
      <h3 className="font-medium">{title}</h3>
      {items.length === 0 ? (
        <p className="text-muted-foreground">{empty}</p>
      ) : (
        <ul className="font-mono text-sm">
          {items.map((text, i) => (
            <li key={i} className="break-all">
              {text}
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

// Environment is folded: most of its values are not shown, and it is long.
function Environment({ env }: { env: ContainerDetail["env"] }) {
  const [open, setOpen] = useState(false)
  if (env.length === 0) return <ListSection title="Environment" items={[]} empty="No environment variables." />
  return (
    <Collapsible open={open} onOpenChange={setOpen}>
      <h3>
        <CollapsibleTrigger asChild>
          <Button type="button" variant="ghost" size="sm" className="-ms-2 font-medium">
            <ChevronRight aria-hidden className={`transition-transform ${open ? "rotate-90" : ""}`} />
            {env.length === 1 ? "1 environment variable" : `${env.length} environment variables`}
          </Button>
        </CollapsibleTrigger>
      </h3>
      <CollapsibleContent>
        <ul aria-label="Environment" className="font-mono text-sm">
          {env.map((v, i) => (
            <li key={i} className="break-all">{`${v.name}=${v.value}`}</li>
          ))}
        </ul>
      </CollapsibleContent>
    </Collapsible>
  )
}

const VERBS = {
  Start: { icon: Play, action: "docker.container.start" },
  Stop: { icon: Square, action: "docker.container.stop" },
  Restart: { icon: RotateCw, action: "docker.container.restart" },
} as const
type Verb = keyof typeof VERBS

function VerbButton({ verb, first, onClick }: { verb: Verb; first: boolean; onClick: () => void }) {
  const { icon: Icon } = VERBS[verb]
  // A read can find the container in a state that has other buttons.
  const button = useRef<HTMLButtonElement>(null)
  useHandOver(button)
  return (
    <Button ref={button} variant="outline" onClick={onClick} {...(first && { [FALLBACK_FOCUS]: "" })}>
      <Icon aria-hidden />
      {verb}
    </Button>
  )
}

// StaysDown is for a running container that Docker does not start again with
// the machine. Darkpanel keeps the containers of its own modules running.
function StaysDown({ detail }: { detail: ContainerDetail }) {
  if (!detail.running || !["", "no"].includes(detail.restartPolicy ?? "") || (detail.owner ?? "") !== "") return null
  const composed = (detail.project ?? "") !== ""
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <p className="text-sm">After a restart of the host this container stays down.</p>
      {composed ? (
        <>
          <p className="text-sm">Give its service restart: unless-stopped in the Compose file, then run Up.</p>
          <p className="text-sm">When the project is a stack, commit that to its repository and deploy it instead.</p>
        </>
      ) : (
        <>
          <CommandBlock label="To have Docker start it again, run on the host" text={`docker update --restart unless-stopped ${plainName(detail.name)}`} />
          <p className="text-sm">Docker refuses this for a container made with --rm: start it anew without that option.</p>
        </>
      )}
    </div>
  )
}

function Inspect({ detail, gone }: { detail: ContainerDetail; gone: boolean }) {
  const state = detail.running ? (detail.health === undefined ? "running" : `running, ${detail.health.status}`) : `${detail.state} (exit code ${detail.exitCode})`
  return (
    <Card>
      <CardHeader>
        <CardTitle>Inspect</CardTitle>
      </CardHeader>
      <CardContent>
        <section aria-label="Inspect" className="flex flex-col gap-4">
          <Definition
            rows={[
              ["Image", detail.image],
              ["State", gone ? undefined : state],
              ["Restart policy", detail.restartPolicy],
              ["Compose project", detail.project],
              ["Compose service", detail.service],
              ["Owner", detail.owner],
              ["ID", detail.id],
            ]}
          />
          {!gone && <StaysDown detail={detail} />}
          <Environment env={detail.env} />
          <ListSection
            title="Mounts"
            items={detail.mounts.map((m) => `${m.source} → ${m.destination}${m.rw ? "" : " (read-only)"}`)}
            empty="No mounts."
          />
          <ListSection
            title="Networks"
            items={detail.networks.map((n) => (n.ipv4 === undefined || n.ipv4 === "" ? n.network : `${n.network} ${n.ipv4}`))}
            empty={noNetwork(detail)}
          />
        </section>
      </CardContent>
    </Card>
  )
}

function noNetwork({ networkOf, networkLost, networkGone }: ContainerDetail): string {
  if (networkOf === undefined) return "Not attached to any network."
  if (networkGone) return "The container whose network it uses is gone. Recreate this one: it cannot start again."
  if (!networkLost) return `Uses the network of container ${networkOf}.`
  return `Lost the network of container ${networkOf}. Restart this container, or recreate it if that one was.`
}

function Unhealthy({ health }: { health: ContainerHealth }) {
  const times = health.failingStreak === 1 ? "The last health check failed" : `The last ${health.failingStreak} health checks failed`
  return (
    <Alert variant="warning" role="status">
      <AlertDescription>
        <p>{`${times}, with exit code ${health.exitCode}.${health.output ? " It printed:" : ""}`}</p>
        {health.output ? <pre className="mt-2 max-h-48 overflow-auto font-mono text-xs wrap-anywhere whitespace-pre-wrap">{health.output}</pre> : null}
      </AlertDescription>
    </Alert>
  )
}

function Unpublished({ ports, attached }: { ports: DockerPort[]; attached: boolean }) {
  const names = [...new Set(ports.map((p) => `${p.publicPort ?? p.privatePort}/${p.proto}`))]
  const one = names.length === 1
  return (
    <Alert variant="warning" role="status">
      <AlertDescription>
        {`${one ? "Port" : "Ports"} ${names.join(", ")} ${one ? "is" : "are"} configured but not published, so nothing outside the container reaches ${one ? "it" : "them"}. ` +
          (attached
            ? `Something else may have had ${one ? "it" : "one of them"} when the container started. If so, free ${one ? "the port" : "the ports"}, then stop and start the container.`
            : "The container has lost its network, and a restart does not bring it back. Connect it to its network again, or bring up its Compose project.")}
      </AlertDescription>
    </Alert>
  )
}

function ModulesError({ error }: { error: unknown }) {
  return (
    <Alert variant="destructive" role="alert">
      <AlertDescription>{`The host's modules could not be read: ${errorMessage(error)}`}</AlertDescription>
    </Alert>
  )
}

function ModuleUnavailable({ label, hostName, reason }: { label: string; hostName: string; reason: string | null }) {
  const why = (reason ?? "no reason was given").replace(/\.$/, "")
  return <p className="wrap-anywhere">{`${label} is unavailable on ${hostName}: ${why}.`}</p>
}

function Exposure({
  hostId,
  containerRef: ref,
  modules,
  modulesPending,
  modulesError,
  hostName,
}: {
  hostId: string
  hostName: string
  containerRef: ContainerRef
  modules: ModuleState[]
  modulesPending: boolean
  modulesError: unknown
}) {
  const operator = useCanOnHost("operate")
  const firewall = modules.find((s) => s.id === FIREWALL_MODULE)
  const usable = firewall !== undefined && firewall.enabled && firewall.available
  const exposure = useQuery({
    queryKey: exposureQueryKey(hostId),
    queryFn: () => readResource<ExposureView>(hostId, FIREWALL_MODULE, "exposure"),
    enabled: usable && ref.ports.length > 0,
  })

  let body
  if (modulesPending) {
    body = <Spinner aria-label="Loading the modules" />
  } else if (modulesError) {
    body = <ModulesError error={modulesError} />
  } else if (firewall === undefined || !firewall.enabled) {
    body = <p>The firewall module is not enabled on this host.</p>
  } else if (isNotInstalled(firewall.reason)) {
    body = (
      <p>
        UFW is not installed.
        {operator && (
          <>
            {" "}
            <Link to={`/hosts/${encodeURIComponent(hostId)}/firewall`} className="underline underline-offset-4">
              Install it on the Firewall page
            </Link>
          </>
        )}
      </p>
    )
  } else if (!firewall.available) {
    body = <ModuleUnavailable label="Firewall" hostName={hostName} reason={firewall.reason} />
  } else if (ref.ports.length === 0) {
    body = <p>This container publishes no ports.</p>
  } else if (exposure.isPending) {
    body = <Spinner aria-label="Loading the exposure" />
  } else if (exposure.isError) {
    body = (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{errorMessage(exposure.error)}</AlertDescription>
      </Alert>
    )
  } else {
    const rows = exposure.data.rows.filter(
      (row) => row.container?.name === ref.name && ref.ports.some((p) => p.protocol === row.proto && p.bindings.some((b) => b.hostPort === row.port)),
    )
    const { unsupported = [], dockerUnavailable } = exposure.data
    const unknown = unsupported.length > 0 ? unsupported.join("; ") : dockerUnavailable
    body =
      rows.length === 0 ? (
        <p className="wrap-anywhere">
          {unknown === undefined ? "The firewall reports no listening port for this container." : `Who reaches this container's ports is unknown: ${unknown}`}
        </p>
      ) : (
        <ul aria-label="Published ports" className="flex flex-col gap-2">
          {rows.map((row, i) => (
            <li key={i} className="flex flex-wrap items-center gap-2">
              <span className="font-mono">{`${row.proto} ${row.addr}:${row.port}`}</span>{" "}
              {row.classes.map((c, j) => (
                <Badge key={j} variant="outline" size="sm">{`${c.class}: ${c.verdict}`}</Badge>
              ))}
            </li>
          ))}
        </ul>
      )
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle>Exposure</CardTitle>
      </CardHeader>
      <CardContent>{body}</CardContent>
    </Card>
  )
}

/** ContainerPage is the page of one container: what the daemon knows, its logs and statistics, its firewall exposure and the actions other modules offer for it. */
export function ContainerPage({ hostId }: { hostId: string }) {
  const { containerId = "" } = useParams()
  const scope = useContext(HostScope)
  const queryClient = useQueryClient()
  const container = useQuery({
    queryKey: ["resource", hostId, "docker.container", containerId],
    queryFn: () => readAction<ContainerDetail>("docker.container.inspect", DOCKER_ACTION_VERSION, { container: containerId }, hostId),
    ...WHILE_SHOWN,
  })
  const failure = useFailure(container)
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const host = hosts.data?.hosts.find((h) => h.id === hostId)
  const modules = host?.modules ?? []
  const hostName = host?.name ?? "this host"

  const [asked, setAsked] = useState<Verb | null>(null)
  const operator = useCanOnHost("operate")
  useFocusFallback(asked !== null)

  const back = [{ label: "Docker", to: `/hosts/${encodeURIComponent(hostId)}/docker` }]
  if (container.data === undefined) {
    if (failure === null) return <Spinner aria-label="Loading the container" />
    return (
      <div className="flex flex-col gap-6">
        <SectionHeader icon={Box} title="Container" breadcrumbs={back} />
        <Alert variant="destructive" role="alert">
          <AlertDescription>{errorMessage(failure)}</AlertDescription>
        </Alert>
      </div>
    )
  }

  const detail = container.data
  const ref = containerRef(hostId, detail)
  const onDone = () => void queryClient.invalidateQueries({ queryKey: ["resource", hostId] })
  const offers = moduleRegistry.flatMap((entry) => {
    const state = modules.find((s) => s.id === entry.id && s.enabled)
    const actions = (entry.containerActions ?? []).filter((action) => scopeAllows(scope, action.scope ?? "operate"))
    return state === undefined || actions.length === 0 ? [] : [{ entry, state, actions }]
  })
  const actions = offers.flatMap((o) => (o.state.available ? o.actions : []))
  // Exposure says it of the firewall.
  const unavailable = offers.filter((o) => !o.state.available && o.entry.id !== FIREWALL_MODULE)

  // The page stays, as a dialog that is open on it goes with it.
  const gone = failure instanceof ApiError && failure.status === 404

  const verbs: Verb[] = hasProcess(detail) ? ["Restart", "Stop"] : ["Start"]

  return (
    <div className="flex flex-col gap-6">
      <SectionHeader
        icon={Box}
        title={ref.name}
        status={gone ? { status: "off", label: "Removed" } : containerPill(detail.running ? "running" : detail.state, detail.health?.status)}
        breadcrumbs={back}
        actions={
          // The module that a container belongs to is the only one that changes it.
          operator && !gone && (detail.owner ?? "") === "" ? (
            verbs.map((verb, i) => <VerbButton key={verb} verb={verb} first={i === 0} onClick={() => setAsked(verb)} />)
          ) : undefined
        }
      />
      {gone ? (
        <Alert variant="warning" role="status">
          <AlertDescription>This container was removed. Below is what it was last.</AlertDescription>
        </Alert>
      ) : (
        <ReadState what="the container" read={container} />
      )}
      {!gone && detail.health?.status === "unhealthy" && <Unhealthy health={detail.health} />}
      {!gone && detail.unpublishedPorts !== undefined && detail.unpublishedPorts.length > 0 && (
        <Unpublished ports={detail.unpublishedPorts} attached={detail.networks.length > 0} />
      )}
      <Card>
        <CardHeader>
          <CardTitle>Logs</CardTitle>
        </CardHeader>
        <CardContent>
          {/* A container that starts again has new streams. */}
          <LogsPanel key={detail.startedAt} hostId={hostId} containerId={detail.id} gone={gone} onEnd={() => void container.refetch()} />
        </CardContent>
      </Card>
      {!gone && (
        <Card>
          <CardHeader>
            <CardTitle>Statistics</CardTitle>
          </CardHeader>
          <CardContent>
            <StatsPanel key={detail.startedAt} hostId={hostId} containerId={detail.id} />
          </CardContent>
        </Card>
      )}
      <Inspect detail={detail} gone={gone} />
      {!gone && <Exposure hostId={hostId} hostName={hostName} containerRef={ref} modules={modules} modulesPending={hosts.isPending} modulesError={hosts.error} />}
      {hosts.isError ? (
        <Card hidden={gone}>
          <CardHeader>
            <CardTitle>Actions</CardTitle>
          </CardHeader>
          <CardContent>
            <ModulesError error={hosts.error} />
          </CardContent>
        </Card>
      ) : actions.length + unavailable.length === 0 ? null : (
        // Hidden and not gone: a dialog of one of them may be open.
        <Card hidden={gone}>
          <CardHeader>
            <CardTitle>Actions</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-6">
            {actions.map((action) => (
              <section key={action.id} aria-label={action.label} className="flex flex-col gap-3">
                <h3 className="font-medium">{action.label}</h3>
                <Suspense fallback={<Spinner aria-label={"Loading " + action.label} />}>
                  <action.render container={ref} onDone={onDone} />
                </Suspense>
              </section>
            ))}
            {unavailable.map(({ entry, state }) => (
              <ModuleUnavailable key={entry.id} label={entry.label} hostName={hostName} reason={state.reason} />
            ))}
          </CardContent>
        </Card>
      )}
      {asked !== null && (
        <DockerChange hostId={hostId} action={VERBS[asked].action} title={`${asked} ${ref.name}`} input={{ container: detail.id }} onClose={() => setAsked(null)} />
      )}
    </div>
  )
}
