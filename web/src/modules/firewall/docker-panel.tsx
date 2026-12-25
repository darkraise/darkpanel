import { useRef, useState, type ReactNode, type RefObject } from "react"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { HOSTS_QUERY_KEY, listHosts, readResource } from "@/api/client"
import { LeavingButton } from "@/components/busy-button"
import { CommandBlock } from "@/components/command-block"
import { ReadState } from "@/components/section"
import { InfoTip } from "@/components/visual/info-tip"
import { StatusPill } from "@/components/visual/status-pill"
import { useReturnFocus } from "@/lib/return-focus"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, WRAPPED } from "@/lib/table"
import { UpdateNowButton } from "@/pages/update-now-dialog"
import { Can } from "@/session/can"
import { containerRuleOf, containerRuleText, removalTitle } from "./container-rule"
import { awaitsTable, backendLine, guideTo } from "./docker-backend"
import { DockerBackendDialog } from "./docker-backend-dialog"
import { DockerSources } from "./docker-sources"
import { FirewallChange } from "./firewall-change"
import { InlineCode } from "./inline-code"
import { KeepIptables } from "./keep-iptables"
import { FIREWALL_MODULE, dockerQueryKey, type BackendName, type ContainerRule, type DockerIssue, type DockerNetwork, type DockerStatus, type Rule } from "./types"

// Docker's backend changes by hand and Darkpanel follows, which somebody may be waiting for.
const WATCH_REFRESH_MS = 5000
const IDLE_REFRESH_MS = 60_000

type BadgeVariant = "default" | "secondary" | "destructive" | "outline"

const HEALTH_BADGES: Record<DockerStatus["health"], BadgeVariant> = {
  ok: "default",
  degraded: "secondary",
  broken: "destructive",
  unsupported: "destructive",
  off: "outline",
}

const LEVEL_BADGES: Record<DockerIssue["level"], BadgeVariant> = {
  broken: "destructive",
  degraded: "secondary",
}

interface Pending {
  action: string
  title: string
  input: Record<string, unknown>
  guided?: boolean // asked for in the guide
}

const PREPARE: Pending = { action: "firewall.docker.repair", title: "Load Darkpanel's table for Docker", input: { gateOnly: true } }
const KEEP: Pending = { action: "firewall.docker.repair", title: "Keep Docker on iptables", input: { pinBackend: true } }

function orNone(value: string | undefined, none: string): string {
  return value === undefined || value === "" ? none : value
}

function protection(n: DockerNetwork): string {
  if (n.protected) return "Protected"
  return n.reason === undefined || n.reason === "" ? "Not protected" : `Not protected: ${n.reason}`
}

function Detection({ docker }: { docker: DockerStatus }) {
  const { strategy, table } = docker.backend ?? {}
  const chips: [string, string][] = [
    ["Docker", orNone(docker.version, "unknown")],
    ["Firewall backend", orNone(docker.driver, "unknown")],
    ...(strategy === "nftables" ? [] : [["Docker chains", orNone(docker.dockerVariant, "none found")] satisfies [string, string]]),
    ["UFW chains", orNone(docker.ufwVariant, "none found")],
  ]
  return (
    <div role="group" aria-label="Docker detection" className="flex flex-wrap items-center gap-1">
      <StatusPill status={docker.supported ? "ok" : "error"} label={docker.supported ? "Supported" : "Unsupported"} />
      <StatusPill status={docker.rawProtection ? "ok" : "warn"} label={docker.rawProtection ? "Raw-table protection loaded" : "Raw-table protection missing"} />
      {table !== undefined && <StatusPill status={table === "loaded" ? "ok" : "error"} label={`Darkpanel table: ${table}`} />}
      {chips.map(([label, value]) => (
        <Badge key={label} variant="outline" aria-label={`${label}: ${value}`}>{`${label}: ${value}`}</Badge>
      ))}
    </div>
  )
}

// UpdateAgent is there for an admin. The host stands in the list that its page has read.
function UpdateAgent({ hostId }: { hostId: string }) {
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const host = hosts.data?.hosts.find((h) => h.id === hostId)
  return host === undefined ? null : <UpdateNowButton host={host} label="Update agent" size="sm" disabled={!host.online} />
}

// Backend says in one line where Docker keeps its rules and what keeps it there.
function Backend({ hostId, docker, ufwOn, region, onPlan }: {
  hostId: string
  docker: DockerStatus
  ufwOn: boolean
  region?: RefObject<HTMLElement | null>
  onPlan: (pending: Pending) => void
}) {
  const line = backendLine(docker, ufwOn)
  if (line === null) return null
  const { text, pill, tip, reasons, help, command, button } = line
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2 text-sm">
        {/* The tip stays beside its text where that takes several lines. */}
        <div className="flex min-w-0 items-center gap-2">
          <div role="status" className="flex min-w-0 flex-wrap items-center gap-2">
            {pill !== undefined && <StatusPill status="ok" label={pill} />}
            <p className="min-w-0 wrap-anywhere">
              <InlineCode text={text} />
            </p>
          </div>
          {tip !== undefined && <InfoTip label={tip.label}>{tip.text}</InfoTip>}
        </div>
        {button === "update" && <Can need="admin"><UpdateAgent hostId={hostId} /></Can>}
        {button === "prepare" && <Can need="operate"><LeavingButton size="sm" busy={false} next={region} onClick={() => onPlan(PREPARE)}>Prepare now</LeavingButton></Can>}
        {button === "keep" && <Can need="operate"><LeavingButton size="sm" variant="outline" busy={false} next={region} onClick={() => onPlan(KEEP)}>Keep iptables</LeavingButton></Can>}
      </div>
      {reasons !== undefined && (
        <Alert variant="warning">
          <AlertDescription className="flex flex-col gap-2">
            <ul aria-label="Reasons against nftables" className="list-disc pl-5 wrap-anywhere">
              {reasons.map((reason) => (
                <li key={reason}>{reason}</li>
              ))}
            </ul>
            {help !== undefined && <p className="wrap-anywhere"><InlineCode text={help} /></p>}
          </AlertDescription>
        </Alert>
      )}
      {command !== undefined && <CommandBlock {...command} />}
    </div>
  )
}

function Issues({ issues }: { issues: DockerIssue[] }) {
  return (
    <ul aria-label="Docker health issues" className="flex flex-col gap-2">
      {issues.map(({ level, reason, detail, command }, i) => (
        <li key={`${level}:${reason}`} className="flex min-w-0 flex-col gap-2">
          <div className="flex min-w-0 items-center gap-2">
            <Badge variant={LEVEL_BADGES[level]} size="sm">{level}</Badge>
            <span className="min-w-0 wrap-anywhere">{reason}</span>
            {detail !== undefined && <InfoTip label={`About: ${reason}`}>{detail}</InfoTip>}
          </div>
          {/* Issues in a row that one command settles show it once, after the last. */}
          {command !== undefined && command !== issues[i + 1]?.command && <CommandBlock label="Run on the host" text={command} />}
        </li>
      ))}
    </ul>
  )
}

function Rules({ label, rules }: { label: string; rules: string[] }) {
  return (
    <ul aria-label={label} className="mt-1 list-disc pl-5 font-mono text-xs wrap-anywhere">
      {rules.map((rule) => (
        <li key={rule}>{rule}</li>
      ))}
    </ul>
  )
}

// Held is as wide as its text up to a limit, so that no column of a table with long names
// is squeezed.
function Held({ children }: { children: string }) {
  return <div className={`max-w-44 ${WRAPPED}`}>{children}</div>
}

function Networks({ networks }: { networks: DockerNetwork[] }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Docker networks" className={`[--density-container-p:0.5rem] ${STACKED_TABLE}`}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Network</TableHead>
            <TableHead>Bridge</TableHead>
            <TableHead>Subnets</TableHead>
            <TableHead>Protection</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {networks.map((n) => (
            <TableRow key={n.id} className={STACKED_ROW}>
              <TableCell data-label="Network" className={STACKED_CELL}><Held>{n.name}</Held></TableCell>
              <TableCell data-label="Bridge" className={`font-mono text-xs ${STACKED_CELL}`}><Held>{n.bridge}</Held></TableCell>
              <TableCell data-label="Subnets" className={`font-mono text-xs ${STACKED_CELL}`}><Held>{n.subnets.join(", ")}</Held></TableCell>
              <TableCell data-label="Protection" className={STACKED_CELL}><Held>{protection(n)}</Held></TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

function Findings({ docker }: { docker: DockerStatus }) {
  const issues = docker.issues ?? []
  const foreignRules = docker.foreignRules ?? []
  const { openPorts = [], unsurePorts = [] } = docker.backend ?? {}
  const manualAllowances = docker.manualAllowances ?? []
  const manualDenials = docker.manualDenials ?? []
  const manualRoutes = docker.manualRoutes ?? []
  return (
    <>
      {!docker.supported && (
        <Alert variant="warning" role="status">
          <AlertTitle as="h2">Unsupported Docker configuration</AlertTitle>
          <AlertDescription>
            <ul aria-label="Unsupported Docker reasons" className="mt-1 list-disc pl-5 wrap-anywhere">
              {(docker.unsupported ?? []).map((reason) => (
                <li key={reason}>{reason}</li>
              ))}
            </ul>
          </AlertDescription>
        </Alert>
      )}
      {issues.length > 0 && <Issues issues={issues} />}
      {docker.repairBlocked !== undefined && (
        <Alert variant="warning" role="status">
          <AlertTitle as="h2">Darkpanel cannot repair this yet</AlertTitle>
          <AlertDescription>
            <p>It changes nothing beside rules that it cannot judge. Settle these first:</p>
            <ul aria-label="Reasons against a repair" className="mt-1 list-disc pl-5 wrap-anywhere">
              {docker.repairBlocked.map((reason) => (
                <li key={reason}>{reason}</li>
              ))}
            </ul>
          </AlertDescription>
        </Alert>
      )}
      {foreignRules.length > 0 && (
        <Alert variant="warning" role="status">
          <AlertTitle as="h2">Rules in DOCKER-USER that Darkpanel did not write</AlertTitle>
          <AlertDescription>
            <p>
              {docker.backend?.strategy === "nftables"
                ? "These rules in DOCKER-USER stop working at the next start of the host."
                : "Darkpanel never discards them by itself."}
            </p>
            <Rules label="Foreign DOCKER-USER rules" rules={foreignRules} />
          </AlertDescription>
        </Alert>
      )}
      {openPorts.length > 0 && (
        <div>
          <p>These published ports are open:</p>
          <Rules label="Open published ports" rules={openPorts} />
        </div>
      )}
      {unsurePorts.length > 0 && (
        <div>
          <p>These published ports may be open, because a rule there cannot be judged:</p>
          <Rules label="Published ports that may be open" rules={unsurePorts} />
        </div>
      )}
      {manualAllowances.length > 0 && (
        <div>
          <p>These manual rules open container ports while Darkpanel&apos;s table is not loaded:</p>
          <Rules label="Manual rules that open container ports" rules={manualAllowances} />
        </div>
      )}
      {manualDenials.length > 0 && (
        <div>
          <p>These manual rules close container ports to those they name, whatever Darkpanel allows:</p>
          <Rules label="Manual rules that close container ports" rules={manualDenials} />
        </div>
      )}
      {manualRoutes.length > 0 && (
        <div>
          <p>These manual route rules do nothing for Docker until a container rule binds a port:</p>
          <Rules label="Manual route rules" rules={manualRoutes} />
        </div>
      )}
      {docker.networks.length > 0 && <Networks networks={docker.networks} />}
    </>
  )
}

// RulesApart lists the stored container rules that no row of the rules table stands for,
// so that they can be deleted too: a denial without an allowance, a rule whose place
// another one has, and what Darkpanel's own table does where Docker uses nftables.
function RulesApart({ rules, onPlan }: { rules: ContainerRule[]; onPlan: (pending: Pending) => void }) {
  if (rules.length === 0) return null
  return (
    <div className="flex flex-col gap-2">
      <p>These container rules are stored, and the rules table has no row for them:</p>
      <ul aria-label="Container rules without a row" className="flex flex-col gap-2">
        {rules.map((rule) => (
          <li key={rule.id} className="flex min-w-0 flex-wrap items-center gap-2">
            <span title={rule.id} className="min-w-0 font-mono text-xs wrap-anywhere">{containerRuleText(rule)}</span>
            <Can need="operate">
              <Button
                variant="outline"
                size="sm"
                aria-label={`Delete container rule: ${containerRuleText(rule)}`}
                onClick={() => onPlan({ action: "firewall.container.remove", title: removalTitle(rule), input: { id: rule.id } })}
              >
                Delete
              </Button>
            </Can>
          </li>
        ))}
      </ul>
    </div>
  )
}

function GuideButton({ docker, button, onGuide }: { docker: DockerStatus; button?: RefObject<HTMLButtonElement | null>; onGuide: (target: BackendName) => void }) {
  const target = guideTo(docker)
  if (target === null) return null
  return (
    <Button ref={button} variant="outline" className="self-start" onClick={() => onGuide(target)}>
      How to change the backend
    </Button>
  )
}

function Actions({ docker, onPlan, children }: { docker: DockerStatus; onPlan: (pending: Pending) => void; children: ReactNode }) {
  const [keep, setKeep] = useState(true)
  const { backend, enabled, supported, health, issues = [], foreignRules = [] } = docker
  const pinnable = backend?.pin === "unset"
  const repairable = enabled && (backend === undefined ? health === "degraded" || health === "broken" : issues.some((issue) => issue.repairable))
  return (
    <div className="flex flex-col gap-3">
      <Can need="operate">{!enabled && pinnable && <KeepIptables checked={keep} disabled={!supported} onChange={setKeep} />}</Can>
      <div className="flex flex-wrap gap-2">
        <Can need="operate">
          {!enabled && (
            <Button
              disabled={!supported}
              onClick={() => onPlan({ action: "firewall.docker.enable", title: "Enable the Docker integration", input: pinnable && keep ? { pinBackend: true } : {} })}
            >
              Enable integration
            </Button>
          )}
          {enabled && (
            <Button
              variant="outline"
              onClick={() => onPlan({ action: "firewall.docker.disable", title: "Disable the Docker integration", input: {} })}
            >
              Disable integration
            </Button>
          )}
          {repairable && (
            <Button onClick={() => onPlan({ action: "firewall.docker.repair", title: "Repair the Docker integration", input: {} })}>Repair</Button>
          )}
          {enabled && foreignRules.length > 0 && backend?.strategy !== "nftables" && (
            <Button
              variant="outline"
              onClick={() =>
                onPlan({
                  action: "firewall.docker.repair",
                  title: "Repair the Docker integration and discard foreign rules",
                  input: { discardForeign: true },
                })
              }
            >
              Repair and discard foreign rules
            </Button>
          )}
        </Can>
        {children}
      </div>
    </div>
  )
}

export interface DockerCardProps {
  hostId: string
  docker: DockerStatus
  ufwOn: boolean
  ufwRules?: Rule[] // the rows of the rules table
  region?: RefObject<HTMLElement | null>
  guideButton?: RefObject<HTMLButtonElement | null>
  onPlan: (pending: Pending) => void
  onGuide: (target: BackendName) => void
  children?: ReactNode // what stands below the actions
}

// DockerCard is what one answer about the Docker integration shows.
export function DockerCard({ hostId, docker, ufwOn, ufwRules, region, guideButton, onPlan, onGuide, children }: DockerCardProps) {
  const opener = <GuideButton docker={docker} button={guideButton} onGuide={onGuide} />
  const apart = ufwRules === undefined ? [] : docker.rules.filter((c) => !ufwRules.some((r) => containerRuleOf(r, [c]) !== undefined))
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          Docker integration
          <Badge variant={HEALTH_BADGES[docker.health]} size="sm">{docker.health}</Badge>
        </CardTitle>
      </CardHeader>
      <CardContent>
        <section aria-label="Docker integration" tabIndex={-1} ref={region} className="flex flex-col gap-6">
          {docker.available ? (
            <Detection docker={docker} />
          ) : (
            <p className="wrap-anywhere">{orNone(docker.reason, "") === "" ? "Docker is not available on this host." : `Docker is not available on this host: ${docker.reason}`}</p>
          )}
          <Backend hostId={hostId} docker={docker} ufwOn={ufwOn} region={region} onPlan={onPlan} />
          {docker.available ? (
            <>
              <Findings docker={docker} />
              <RulesApart rules={apart} onPlan={onPlan} />
              <Actions docker={docker} onPlan={onPlan}>{opener}</Actions>
            </>
          ) : (
            <>
              <RulesApart rules={apart} onPlan={onPlan} />
              {opener}
            </>
          )}
          {children}
        </section>
      </CardContent>
    </Card>
  )
}

// DockerPanel shows what the Docker integration found on the host and its
// health, enables, disables or repairs it through the change dialog, and
// tells how Docker's firewall backend is changed. The dialogs stand outside
// of what an answer shows, since Docker does not answer while it restarts.
export function DockerPanel({ hostId, ufwOn, ufwRules }: { hostId: string; ufwOn: boolean; ufwRules?: Rule[] }) {
  const [pending, setPending] = useState<Pending | null>(null)
  // The backend the open guide leads to. It stays when Docker has got there.
  const [guide, setGuide] = useState<BackendName | null>(null)
  const [answered, setAnswered] = useState(false)
  const region = useRef<HTMLElement>(null)
  // Once Docker has restarted, the button that opened the guide is a new one.
  const guideButton = useReturnFocus(guide !== null || pending?.guided === true, region)
  const read = useQuery({
    queryKey: dockerQueryKey(hostId),
    queryFn: () => readResource<DockerStatus>(hostId, FIREWALL_MODULE, "docker"),
    refetchInterval: ({ state }) => (guide !== null || awaitsTable(state.data, ufwOn) ? WATCH_REFRESH_MS : IDLE_REFRESH_MS),
  })
  const state = <ReadState what="the Docker integration" read={read} />
  const docker = read.data
  if (docker === undefined) return state
  if (docker.available && !answered) setAnswered(true)
  const { backend } = docker

  return (
    <>
      {state}
      <DockerCard hostId={hostId} docker={docker} ufwOn={ufwOn} ufwRules={ufwRules} region={region} guideButton={guideButton} onPlan={setPending} onGuide={setGuide}>
        {/* Kept while Docker restarts: a draft in it, or the countdown of its change, would go. */}
        {answered && (
          <div hidden={!docker.available} className="flex flex-col gap-6">
            <DockerSources hostId={hostId} docker={docker} fallbackFocus={region} />
          </div>
        )}
      </DockerCard>
      {backend !== undefined && (
        <DockerBackendDialog
          hostId={hostId}
          docker={docker}
          backend={backend}
          ufwOn={ufwOn}
          target={guide}
          onClose={() => setGuide(null)}
          onPrepare={() => {
            setGuide(null)
            setPending({ ...PREPARE, guided: true })
          }}
        />
      )}
      <FirewallChange
        hostId={hostId}
        action={pending?.action ?? "firewall.docker.enable"}
        title={pending?.title ?? ""}
        input={pending?.input ?? null}
        onClose={() => setPending(null)}
        fallbackFocus={region}
      />
    </>
  )
}
