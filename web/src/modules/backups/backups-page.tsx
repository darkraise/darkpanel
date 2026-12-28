import { useEffect, useRef, useState } from "react"
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query"
import { CalendarClock, DatabaseBackup, MoreHorizontal, RotateCw } from "lucide-react"
import { Link } from "react-router"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { Label } from "darkraise-ui/components/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { toast } from "darkraise-ui/components/sonner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { ApiError, errorMessage, HOSTS_QUERY_KEY, listHosts, readAction } from "@/api/client"
import { ChangeDialog } from "@/components/change-dialog"
import { DeleteItem } from "@/components/delete-item"
import { Loading, MorePages, ReadState, SectionTitle, Truncated } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { InfoTip } from "@/components/visual/info-tip"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { DESTINATIONS_QUERY_KEY, isAt, KIND_LABELS, listDestinations, withPort, type DestinationKind } from "@/lib/backup-destinations"
import { useChangeEnd } from "@/lib/change-output"
import { formatAgo, formatBytes, formatTime, zoneNote } from "@/lib/format"
import { FALLBACK_FOCUS, useFocusFallback, useHandOver, useMenuDialogFocus } from "@/lib/return-focus"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { applied } from "@/lib/users"
import { isAdmin, useCanOnHost } from "@/session/can"
import { useSession } from "@/session/use-session"
import { backupsKey, KIND_TEXT, plansStatus, planStatus, shortId, snapshotPath, sourceName, sourcesSummary, type BackupPlan, type Repo, type RestoredCopy, type Snapshot, type SnapshotPage } from "./backups"
import { CopyPath } from "./copy-path"
import { revealKit } from "./kit"
import { PlanForm } from "./plan-form"
import { RecoveryKitDialog } from "./recovery-kit"
import { RepoSetup, type Again, type NewKit } from "./repo-setup"
import { Restore, type RestoreOf } from "./restore-dialog"
import { RunsPanel } from "./runs-panel"

const RUNNING_REFRESH_MS = 5000
const IDLE_REFRESH_MS = 60_000

const DELETE_COPY = "backups.restore.delete"

// Pending is one change a button or a menu asks for, planned in ChangeDialog.
interface Pending {
  action: string
  title: string
  input: Record<string, unknown>
  done: string
  note?: string
}

function destinationLabel(repo: Repo): string {
  return `${repo.destinationName} (${KIND_LABELS[repo.kind as DestinationKind] ?? repo.kind})`
}

function RepoMenu({ repo, plans, onPick }: { repo: Repo; plans: number; onPick: (p: "reveal" | "forget") => void }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus(onPick)
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for ${repo.destinationName}`}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        <DropdownMenuItem onSelect={() => pick("reveal")}>Reveal recovery kit</DropdownMenuItem>
        <DeleteItem disabled={plans > 0} onSelect={() => pick("forget")}>
          <span className="flex flex-col">
            Forget
            {plans > 0 && <span className="text-xs">{`Used by ${plans} ${plans === 1 ? "plan" : "plans"}`}</span>}
          </span>
        </DeleteItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

// SetUpAgain goes once the repository is set up again.
function SetUpAgain({ repo, onPick }: { repo: Repo; onPick: (repo: Repo) => void }) {
  const { trigger, pick } = useMenuDialogFocus(onPick)
  useHandOver(trigger)
  return (
    <Button ref={trigger} size="sm" variant="outline" className="mt-1" aria-label={`Set up again: ${repo.destinationName}`} onClick={() => pick(repo)}>
      Set up again
    </Button>
  )
}

// Standing is what the controller says of a repository, which only a fleet admin
// can read.
interface Standing {
  // Where the repository is, with the port that the host does not say.
  place?: string
  // The destination's location, when the repository is not there.
  expected?: string
  // The repository is there, but not under the name the controller has.
  renamed: boolean
  // The controller does not hold its password.
  unheld: boolean
  // The host is sent no credentials.
  withheld: boolean
}

interface RepoCardProps extends Standing {
  repo: Repo
  plans: number
  outOfDate: boolean
  admin: boolean
  onPick: (repo: Repo, p: "reveal" | "forget" | "again") => void
}

const RENAMED = "Under another name"

function RepoCard({ repo, plans, outOfDate, place, expected, renamed, unheld, withheld, admin, onPick }: RepoCardProps) {
  const places: [string, string | undefined][] = [
    ["Location", place ?? repo.location],
    ["Location of the destination", expected],
  ]
  const figures: [string, string][] = [
    ["Size", repo.size === 0 ? "Not measured yet" : formatBytes(repo.size)],
    ["Snapshots", String(repo.snapshots)],
    ["Last check", (repo.lastCheck ?? "") === "" ? "Never" : formatAgo(repo.lastCheck ?? "")],
  ]
  return (
    <Card>
      <CardHeader className="flex flex-row items-start justify-between gap-2">
        <div className="flex min-w-0 flex-col items-start gap-1">
          <CardTitle>
            <h3>Repository</h3>
          </CardTitle>
          <CardDescription className="wrap-anywhere">{destinationLabel(repo)}</CardDescription>
          {expected !== undefined && <StatusPill status="warn" label="Not where Darkpanel expects it" />}
          {renamed && (
            <span className="flex items-center gap-1">
              <StatusPill status="warn" label={RENAMED} />
              <InfoTip label={`About: ${RENAMED}`}>
                {`The host has it under another name than an admin set it up. If that is right, ${withheld ? "" : "withhold the credentials from the host at the destination, then "}set it up again with the location from the recovery kit.`}
              </InfoTip>
            </span>
          )}
          {unheld && <StatusPill status="warn" label="Password not held by Darkpanel" />}
          {withheld ? <StatusPill status="warn" label="No new credentials" /> : outOfDate && <StatusPill status="warn" label="Credentials out of date" />}
          {(withheld || unheld) && <SetUpAgain repo={repo} onPick={(r) => onPick(r, "again")} />}
        </div>
        {admin && <RepoMenu repo={repo} plans={plans} onPick={(p) => onPick(repo, p)} />}
      </CardHeader>
      <CardContent>
        <dl className="grid grid-cols-2 gap-x-6 gap-y-2 text-sm md:grid-cols-4">
          {places.map(
            ([label, place]) =>
              place !== undefined && (
                <div key={label} className="col-span-2 min-w-0 md:col-span-4">
                  <dt className="text-muted-foreground">{label}</dt>
                  <dd className="font-mono text-xs wrap-anywhere">{place}</dd>
                </div>
              ),
          )}
          {figures.map(([label, value]) => (
            <div key={label}>
              <dt className="text-muted-foreground">{label}</dt>
              <dd className="tabular-nums">{value}</dd>
            </div>
          ))}
        </dl>
      </CardContent>
    </Card>
  )
}

function PlanMenu({ plan, onPick, onEdit }: { plan: BackupPlan; onPick: (p: Pending) => void; onEdit: (p: BackupPlan) => void }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus((p: Pending | null) => (p === null ? onEdit(plan) : onPick(p)))
  const s = plan.slug
  const items: [string, Pending | null][] = [
    ["Edit", null],
    plan.enabled
      ? ["Disable", { action: "backups.plan.disable", title: `Disable ${s}`, input: { slug: s }, done: `${s} disabled` }]
      : ["Enable", { action: "backups.plan.enable", title: `Enable ${s}`, input: { slug: s }, done: `${s} enabled` }],
  ]
  const remove = { action: "backups.plan.delete", title: `Delete ${s}`, input: { slug: s }, done: `${s} deleted`, note: "The plan stops. The snapshots it made stay, and no run removes them any more." }
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for ${s}`}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        {items.map(([label, item]) => (
          <DropdownMenuItem key={label} onSelect={() => pick(item)}>
            {label}
          </DropdownMenuItem>
        ))}
        <DeleteItem onSelect={() => pick(remove)}>Delete</DeleteItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function nextRun(p: BackupPlan): string {
  if (!p.enabled) return "Disabled"
  return (p.nextRun ?? "") === "" ? "—" : formatTime(p.nextRun ?? null)
}

function PlansTable({ plans, operator, admin, onPick, onEdit, onRuns }: { plans: BackupPlan[]; operator: boolean; admin: boolean; onPick: (p: Pending) => void; onEdit: (p: BackupPlan) => void; onRuns: (slug: string, opener: HTMLElement) => void }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Backup plans" ref={focusableScroller("Backup plans table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Sources</TableHead>
            <TableHead>Schedule</TableHead>
            <TableHead>Next run</TableHead>
            <TableHead>Last run</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {plans.map((p) => {
            const [status, label] = planStatus(p)
            const s = p.slug
            return (
              <TableRow key={s} className={STACKED_ROW}>
                <TableCell data-label="Name" className={STACKED_CELL}>
                  <span className="font-mono text-xs">
                    <Truncated text={s} width="24ch" />
                  </span>
                </TableCell>
                <TableCell data-label="Sources" className={`min-w-36 whitespace-normal ${STACKED_CELL}`}>
                  <span className="@max-3xl:text-right">{sourcesSummary(p)}</span>
                </TableCell>
                <TableCell data-label="Schedule" className={`min-w-40 whitespace-normal ${STACKED_CELL}`}>
                  <span className="@max-3xl:text-right">{p.scheduleText}</span>
                </TableCell>
                <TableCell data-label="Next run" className={`whitespace-nowrap ${STACKED_CELL}`}>
                  {nextRun(p)}
                </TableCell>
                <TableCell data-label="Last run" className={STACKED_CELL}>
                  <div className="flex flex-wrap items-center gap-x-2 gap-y-1 @max-3xl:justify-end">
                    <StatusPill status={status} label={label} icon={p.running ? RotateCw : undefined} live />
                    {(p.lastRunAt ?? "") !== "" && (
                      <span className="whitespace-nowrap text-muted-foreground" title={formatTime(p.lastRunAt ?? null)}>
                        {p.running ? `Last ${formatAgo(p.lastRunAt ?? "").toLowerCase()}` : formatAgo(p.lastRunAt ?? "")}
                      </span>
                    )}
                  </div>
                </TableCell>
                <TableCell className={STACKED_CELL}>
                  <div className="flex w-full justify-end gap-1">
                    <Button size="sm" variant="ghost" aria-label={`View runs of ${s}`} onClick={(e) => onRuns(s, e.currentTarget)}>
                      View runs
                    </Button>
                    {operator && (
                      // Not the disabled attribute, which would drop the focus
                      // the moment the run this button started shows.
                      <Button
                        size="sm"
                        variant="outline"
                        aria-label={`Run now: ${s}`}
                        aria-disabled={p.running}
                        className="aria-disabled:cursor-not-allowed aria-disabled:opacity-50"
                        onClick={() => {
                          if (!p.running) onPick({ action: "backups.plan.run", title: `Run ${s} now`, input: { slug: s }, done: "Started" })
                        }}
                      >
                        Run now
                      </Button>
                    )}
                    {admin && <PlanMenu plan={p} onPick={onPick} onEdit={onEdit} />}
                  </div>
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}

function SnapshotsTable({ hostId, repo, snapshots, onRestore }: { hostId: string; repo: string; snapshots: Snapshot[]; onRestore?: (s: Snapshot) => void }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Snapshots" ref={focusableScroller("Snapshots table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Time</TableHead>
            <TableHead>Plan</TableHead>
            <TableHead>Kind</TableHead>
            <TableHead>Source</TableHead>
            <TableHead>Size</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {snapshots.map((s) => (
            <TableRow key={s.id} className={STACKED_ROW}>
              <TableCell data-label="Time" className={`whitespace-nowrap ${STACKED_CELL}`}>
                {formatTime(s.time)}
              </TableCell>
              <TableCell data-label="Plan" className={STACKED_CELL}>
                <div className="flex min-w-0 flex-col items-start gap-1 @max-3xl:items-end">
                  {s.preRestoreOf !== undefined ? (
                    <Badge variant="outline" title={`Taken before a restore of ${s.preRestoreOf}`}>
                      Pre-restore
                    </Badge>
                  ) : (
                    <span className="max-w-full font-mono text-xs">
                      <Truncated text={s.plan ?? "—"} width="24ch" />
                    </span>
                  )}
                  {s.otherHost === true && <Badge variant="outline">Other host</Badge>}
                </div>
              </TableCell>
              <TableCell data-label="Kind" className={STACKED_CELL}>
                {KIND_TEXT[s.kind]}
              </TableCell>
              <TableCell data-label="Source" className={STACKED_CELL}>
                <div className="flex min-w-0 flex-col items-start gap-1 @max-3xl:items-end">
                  <span className="max-w-full font-mono text-xs">
                    <Truncated text={sourceName(s)} width="28ch" />
                  </span>
                  {s.incomplete === true && <StatusPill status="warn" label="Incomplete" />}
                  {s.unconfirmed === true && <StatusPill status="warn" label="Not confirmed complete" />}
                </div>
              </TableCell>
              <TableCell data-label="Size" className={`whitespace-nowrap ${STACKED_CELL}`}>
                {formatBytes(s.size)}
              </TableCell>
              <TableCell className={s.kind === "db" && onRestore === undefined ? "@max-3xl:hidden" : STACKED_CELL}>
                <div className="flex w-full justify-end gap-1">
                  {s.kind !== "db" && (
                    <Button asChild size="sm" variant="ghost">
                      <Link to={snapshotPath(hostId, repo, s.id)} state={s} aria-label={`Browse snapshot ${shortId(s.id)}`}>
                        Browse
                      </Link>
                    </Button>
                  )}
                  {onRestore !== undefined && (
                    <Button size="sm" variant="outline" aria-label={`Restore snapshot ${shortId(s.id)}`} onClick={() => onRestore(s)}>
                      Restore
                    </Button>
                  )}
                </div>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

// An entry of the filter of the snapshots: what they have in common, and its name.
interface Shared {
  key: string
  label: string
  has: (s: Snapshot) => boolean
}

// sharedBy lists the plans and the sources of the snapshots, each once.
function sharedBy(snapshots: Snapshot[]): Shared[] {
  const found = new Map<string, Shared>()
  for (const s of snapshots) {
    const source = `${KIND_TEXT[s.kind]} ${sourceName(s)}`
    if (s.plan !== undefined) found.set(`plan ${s.plan}`, { key: `plan ${s.plan}`, label: `Plan ${s.plan}`, has: (o) => o.plan === s.plan })
    found.set(`source ${source}`, { key: `source ${source}`, label: source, has: (o) => `${KIND_TEXT[o.kind]} ${sourceName(o)}` === source })
  }
  const all = [...found.values()].sort((a, b) => a.label.localeCompare(b.label))
  return [...all.filter((o) => o.key.startsWith("plan ")), ...all.filter((o) => o.key.startsWith("source "))]
}

const ALL = "all"

function Snapshots({ hostId, repos, plans, onRestore }: { hostId: string; repos: Repo[]; plans: BackupPlan[]; onRestore?: (of: RestoreOf) => void }) {
  const [picked, setPicked] = useState<string | null>(null)
  const used = repos.find((r) => plans.some((p) => p.repo === r.destination)) ?? repos.find((r) => r.snapshots > 0) ?? repos[0]
  const repo = repos.find((r) => r.destination === picked)?.destination ?? used?.destination ?? ""
  const list = useInfiniteQuery({
    queryKey: backupsKey(hostId, "snapshot.list", repo),
    initialPageParam: "",
    queryFn: ({ pageParam }) => readAction<SnapshotPage>("backups.snapshot.list", 1, { repo, ...(pageParam !== "" && { cursor: pageParam }) }, hostId),
    getNextPageParam: (last) => ((last.cursor ?? "") === "" ? undefined : last.cursor),
  })
  const read = list.data?.pages.flatMap((p) => p.snapshots) ?? []
  const [wanted, setWanted] = useState(ALL)
  const choices = sharedBy(read)
  // Another repository, or one whose snapshots are gone, may not have what was chosen.
  const chosen = choices.find((o) => o.key === wanted)
  const snapshots = chosen === undefined ? read : read.filter(chosen.has)
  return (
    <section aria-labelledby="backup-snapshots" className="flex flex-col gap-3">
      <SectionTitle
        id="backup-snapshots"
        title="Snapshots"
        action={
          repos.length > 1 ? (
            <div className="flex min-w-0 items-center gap-2">
              <Label htmlFor="snapshots-repo">Repository</Label>
              <Select value={repo} onValueChange={setPicked}>
                <SelectTrigger id="snapshots-repo" className="w-56 min-w-0">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {repos.map((r) => (
                    <SelectItem key={r.destination} value={r.destination}>
                      {destinationLabel(r)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          ) : undefined
        }
      />
      <ReadState what="the snapshots" read={list} />
      {choices.length > 2 && (
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <Label htmlFor="snapshots-of">Show</Label>
          <Select value={chosen?.key ?? ALL} onValueChange={setWanted}>
            <SelectTrigger id="snapshots-of" className="w-72 max-w-full min-w-0">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL}>All snapshots</SelectItem>
              {choices.map((o) => (
                <SelectItem key={o.key} value={o.key}>
                  {o.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <span role="status" aria-label="Snapshots shown" className="text-xs text-muted-foreground">
            {chosen === undefined ? "" : `${snapshots.length} of the ${read.length} ${list.hasNextPage ? "newest" : "snapshots"}`}
          </span>
        </div>
      )}
      {list.data === undefined ? null : snapshots.length === 0 ? (
        <p className="text-sm text-muted-foreground">No snapshots yet. The first run of a plan makes them.</p>
      ) : (
        <SnapshotsTable hostId={hostId} repo={repo} snapshots={snapshots} onRestore={onRestore && ((snapshot) => onRestore({ repo, snapshot }))} />
      )}
      {snapshots.some((s) => s.otherHost === true) && (
        <p className="text-sm text-muted-foreground">Other host: another one uses this repository, or this host was enrolled anew since.</p>
      )}
      {snapshots.some((s) => s.incomplete === true) && (
        <p className="text-sm text-muted-foreground">Incomplete: restic could not read every file, or a container used the volume meanwhile.</p>
      )}
      {snapshots.some((s) => s.unconfirmed === true) && (
        <p className="text-sm text-muted-foreground">This host has no record of these dumps, so nothing tells whether they finished.</p>
      )}
      <MorePages shown={read.length} thing="snapshots" list={list} />
    </section>
  )
}

// RestoredCopies lists the copies that are still on the host.
function RestoredCopies({ hostId, onDelete }: { hostId: string; onDelete?: (r: RestoredCopy) => void }) {
  const list = useQuery({ queryKey: backupsKey(hostId, "restore.list"), queryFn: () => readAction<{ restores: RestoredCopy[] }>("backups.restore.list", 1, {}, hostId) })
  const what = (r: RestoredCopy) => (r.paths.length === 0 ? "Whole snapshot" : `${r.paths.length} ${r.paths.length === 1 ? "path" : "paths"}`)
  return (
    <section aria-labelledby="backup-copies" className="flex flex-col gap-3">
      <SectionTitle id="backup-copies" title="Restored copies" />
      <ReadState what="the restored copies" read={list} />
      {list.data === undefined ? null : list.data.restores.length === 0 ? (
        <p className="text-sm text-muted-foreground">No restored copies. Restore on a snapshot makes one.</p>
      ) : (
        <div className={STACKED_FRAME}>
          <Table aria-label="Restored copies" ref={focusableScroller("Restored copies table")} className={STACKED_TABLE}>
            <TableHeader className={STACKED_HEAD}>
              <TableRow>
                <TableHead>Restored</TableHead>
                <TableHead>Snapshot</TableHead>
                <TableHead>What</TableHead>
                <TableHead>Path on the host</TableHead>
                <TableHead>Size</TableHead>
                {onDelete !== undefined && (
                  <TableHead>
                    <span className="sr-only">Actions</span>
                  </TableHead>
                )}
              </TableRow>
            </TableHeader>
            <TableBody className={STACKED_BODY}>
              {list.data.restores.map((r) => (
                <TableRow key={r.id} className={STACKED_ROW}>
                  <TableCell data-label="Restored" className={`whitespace-nowrap ${STACKED_CELL}`}>
                    {formatTime(r.createdAt)}
                  </TableCell>
                  <TableCell data-label="Snapshot" className={STACKED_CELL}>
                    <span className="font-mono text-xs">{shortId(r.snapshot)}</span>
                  </TableCell>
                  <TableCell data-label="What" className={`whitespace-nowrap ${STACKED_CELL}`}>
                    {what(r)}
                  </TableCell>
                  <TableCell data-label="Path on the host" className={`max-w-[52ch] min-w-60 whitespace-normal ${STACKED_CELL}`}>
                    <span className="min-w-0 font-mono text-xs wrap-anywhere @max-3xl:text-right">
                      <CopyPath hostId={hostId} path={r.path} />
                    </span>
                  </TableCell>
                  <TableCell data-label="Size" className={`whitespace-nowrap ${STACKED_CELL}`}>
                    {formatBytes(r.size)}
                  </TableCell>
                  {onDelete !== undefined && (
                    <TableCell className={STACKED_CELL}>
                      <div className="flex w-full justify-end">
                        <Button size="sm" variant="outline" aria-label={`Delete the restored copy ${r.id}`} onClick={() => onDelete(r)}>
                          Delete
                        </Button>
                      </div>
                    </TableCell>
                  )}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </section>
  )
}

// useRunEnd refreshes what a run changes once the plan list shows a new last
// run: a run ends on the host, and no event tells the browser.
function useRunEnd(hostId: string, plans: BackupPlan[] | undefined) {
  const client = useQueryClient()
  const lastRuns = plans?.map((p) => `${p.slug} ${p.lastRunAt ?? ""}`).join("\n")
  const seen = useRef(lastRuns)
  useEffect(() => {
    if (lastRuns === undefined || seen.current === lastRuns) return
    const first = seen.current === undefined
    seen.current = lastRuns
    if (first) return
    for (const read of ["repo.list", "run.list", "snapshot.list"]) void client.invalidateQueries({ queryKey: backupsKey(hostId, read) })
  }, [client, hostId, lastRuns])
}

// BackupsPage is the Backups tab (UI-2): the host's repositories, its plans
// with their runs, and the snapshots.
export function BackupsPage({ hostId }: { hostId: string }) {
  const admin = useCanOnHost("admin")
  const operator = useCanOnHost("operate")
  const fleetAdmin = isAdmin(useSession().session)
  const client = useQueryClient()
  const repos = useQuery({ queryKey: backupsKey(hostId, "repo.list"), queryFn: () => readAction<{ repos: Repo[] }>("backups.repo.list", 1, {}, hostId) })
  const plans = useQuery({
    queryKey: backupsKey(hostId, "plan.list"),
    queryFn: () => readAction<{ plans: BackupPlan[]; timeZone?: string }>("backups.plan.list", 1, {}, hostId),
    refetchInterval: (q) => (q.state.data?.plans.some((p) => p.running) ? RUNNING_REFRESH_MS : IDLE_REFRESH_MS),
  })
  const names = useQuery({
    queryKey: [...DESTINATIONS_QUERY_KEY, "names"],
    queryFn: () => readAction<{ destinations: { id: string; credentialsVersion: number }[] }>("backups.destination.names", 1),
    enabled: admin,
  })
  const destinations = useQuery({ queryKey: DESTINATIONS_QUERY_KEY, queryFn: listDestinations, enabled: fleetAdmin })
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const hostName = hosts.data?.hosts.find((h) => h.id === hostId)?.name ?? hostId
  useRunEnd(hostId, plans.data?.plans)
  const zone = zoneNote(plans.data?.timeZone)

  const [pending, setPending] = useState<Pending | null>(null)
  const [kit, setKit] = useState<NewKit | null>(null)
  const [setup, setSetup] = useState<{ again?: Again } | null>(null)
  const [form, setForm] = useState<{ plan?: BackupPlan } | null>(null)
  // Whether the change the form asked for was applied, which ends the form.
  const saved = useRef(false)
  const [revealError, setRevealError] = useState<string | null>(null)
  const [restoring, setRestoring] = useState<RestoreOf | null>(null)
  // The deletion of a copy that was applied; a large one takes a while.
  const [deleting, setDeleting] = useState<string | null>(null)
  useChangeEnd(deleting, () => void client.invalidateQueries({ queryKey: backupsKey(hostId, "restore.list") }))
  const [runsOf, setRunsOf] = useState<string | null>(null)
  const runsRef = useRef<HTMLElement>(null)
  const runsOpener = useRef<HTMLElement | null>(null)
  useFocusFallback(pending !== null || kit !== null || setup !== null || form !== null || restoring !== null)

  function openRuns(slug: string, opener: HTMLElement) {
    runsOpener.current = opener
    setRunsOf(slug)
    window.setTimeout(() => runsRef.current?.focus(), 0)
  }

  function closeRuns() {
    setRunsOf(null)
    runsOpener.current?.focus()
  }

  async function pickRepo(repo: Repo, p: "reveal" | "forget" | "again") {
    setRevealError(null)
    if (p === "again") {
      setSetup({ again: { destination: { id: repo.destination, name: repo.destinationName, location: destinationOf(repo)?.location ?? "" }, held: !standing(repo).unheld } })
      return
    }
    if (p === "forget") {
      setPending({
        action: "backups.repo.forget",
        title: `Forget ${repo.destinationName}`,
        input: { destination: repo.destination },
        done: `${repo.destinationName} forgotten`,
        note: standing(repo).unheld
          ? "Save the recovery kit first: Darkpanel does not hold the password, and forgetting deletes the host's copy. The data at the destination stays."
          : "Darkpanel forgets the repository on this host. Its data at the destination stays.",
      })
      return
    }
    try {
      setKit({ destination: repo.destination, kit: await revealKit(hostId, repo.destination) })
    } catch (err) {
      // The caller closed the step-up dialog.
      if (err instanceof ApiError && err.code === "auth.step_up_required") return
      setRevealError(errorMessage(err))
    }
  }

  const outOfDate = (repo: Repo) => (names.data?.destinations.find((d) => d.id === repo.destination)?.credentialsVersion ?? 0) > repo.credentialsVersion
  const destinationOf = (repo: Repo) => destinations.data?.destinations.find((d) => d.id === repo.destination)
  function standing(repo: Repo): Standing {
    const d = destinationOf(repo)
    const has = (named: string[] | undefined) => named?.includes(hostName) === true
    const [elsewhere, there] = [has(d?.elsewhere), d !== undefined && isAt(d, repo.location ?? "")]
    return { place: there ? withPort(d, repo.location ?? "") : undefined, expected: elsewhere && !there && d !== undefined ? withPort(d, d.location) : undefined, renamed: elsewhere && there, unheld: has(d?.withoutPassword), withheld: has(d?.credentialsWithheld) }
  }
  const usedBy = (repo: Repo) => plans.data?.plans.filter((p) => p.repo === repo.destination).length ?? 0

  const taken = repos.data?.repos.map((r) => r.destination) ?? []
  const setUp = (
    <Button variant={taken.length === 0 ? "default" : "outline"} onClick={() => setSetup({})}>
      Set up a repository
    </Button>
  )
  const addPlan = <Button onClick={() => setForm({})}>Add plan</Button>

  let body
  if (repos.data?.repos.length === 0) {
    body = (
      <Empty
        icon={DatabaseBackup}
        title="No repository on this host"
        description={admin && !fleetAdmin ? "Ask a fleet admin to set up a repository." : "A repository holds this host's snapshots at a backup destination."}
        action={fleetAdmin ? setUp : undefined}
      />
    )
  } else if (repos.data !== undefined) {
    body = (
      <>
        <div className={repos.data.repos.length > 1 ? "grid gap-4 xl:grid-cols-2" : "grid gap-4"}>
          {repos.data.repos.map((r) => (
            <RepoCard key={r.destination} repo={r} plans={usedBy(r)} outOfDate={outOfDate(r)} {...standing(r)} admin={admin} onPick={(repo, p) => void pickRepo(repo, p)} />
          ))}
        </div>
        {revealError !== null && (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{`Couldn't reveal the recovery kit: ${revealError}`}</AlertDescription>
          </Alert>
        )}
        <section aria-labelledby="backup-plans" className="flex flex-col gap-3">
          <SectionTitle id="backup-plans" title="Plans" action={admin && plans.data !== undefined && plans.data.plans.length > 0 ? addPlan : undefined} />
          <ReadState what="the backup plans" read={plans} loading={<Loading label="Loading the plans" />} />
          {plans.data === undefined ? null : plans.data.plans.length === 0 ? (
            <Empty icon={CalendarClock} title="No backup plans yet" description="A plan backs up paths, volumes and databases on a schedule." action={admin ? addPlan : undefined} />
          ) : (
            <>
              <PlansTable plans={plans.data.plans} operator={operator} admin={admin} onPick={setPending} onEdit={(plan) => setForm({ plan })} onRuns={openRuns} />
              {zone !== null && <p className="text-xs text-muted-foreground">{zone}</p>}
            </>
          )}
        </section>
        {runsOf !== null && <RunsPanel key={runsOf} hostId={hostId} plan={runsOf} ref={runsRef} onClose={closeRuns} />}
        {(repos.data.repos.length === 1 || !plans.isPending) && <Snapshots hostId={hostId} repos={repos.data.repos} plans={plans.data?.plans ?? []} onRestore={admin ? setRestoring : undefined} />}
        <RestoredCopies
          hostId={hostId}
          onDelete={
            admin
              ? (r) =>
                  setPending({
                    action: DELETE_COPY,
                    title: "Delete the restored copy",
                    input: { id: r.id },
                    done: "Copy deleted",
                    note: "The copy's folder is deleted. The snapshot stays in the repository.",
                  })
              : undefined
          }
        />
      </>
    )
  }

  return (
    <div className="flex flex-col gap-6">
      <div role="group" aria-label="Backups" tabIndex={-1} className="rounded-md outline-none" {...{ [FALLBACK_FOCUS]: "" }}>
        <SectionHeader
          icon={DatabaseBackup}
          title="Backups"
          status={plansStatus(plans.data?.plans ?? [])}
          actions={taken.length > 0 && fleetAdmin && names.data?.destinations.some((d) => !taken.includes(d.id)) === true ? setUp : undefined}
        />
      </div>
      <ReadState what="the repositories" read={repos} />
      {body}
      {setup !== null && (
        <RepoSetup
          hostId={hostId}
          hostName={hostName}
          taken={taken}
          again={setup.again}
          onClose={() => setSetup(null)}
          onKit={(made) => {
            setSetup(null)
            setKit(made)
          }}
        />
      )}
      <Restore hostId={hostId} of={restoring} onClose={() => setRestoring(null)} />
      {kit !== null && <RecoveryKitDialog hostId={hostId} hostName={hostName} {...kit} onClose={() => setKit(null)} />}
      {form !== null && (
        <PlanForm
          hostId={hostId}
          hostName={hostName}
          repos={repos.data?.repos ?? []}
          plan={form.plan}
          hidden={pending !== null}
          onCancel={() => setForm(null)}
          onReview={(input) => {
            const editing = form.plan !== undefined
            saved.current = false
            setPending({
              action: editing ? "backups.plan.update" : "backups.plan.create",
              title: editing ? `Edit ${input.slug}` : `Add the plan ${input.slug}`,
              input: { ...input },
              done: editing ? `${input.slug} saved` : `${input.slug} added`,
            })
          }}
        />
      )}
      {pending !== null && (
        <ChangeDialog
          open
          onOpenChange={(open) => {
            if (open) return
            setPending(null)
            if (saved.current) setForm(null)
          }}
          title={pending.title}
          note={pending.note}
          target={{ name: pending.action, version: 1, hostId, module: "backups" }}
          input={pending.input}
          onApplied={(c) => {
            void client.invalidateQueries({ queryKey: backupsKey(hostId, "plan.list") })
            void client.invalidateQueries({ queryKey: backupsKey(hostId, "repo.list") })
            if (pending.action === DELETE_COPY) setDeleting(c.id)
            if (applied(c)) {
              saved.current = true
              toast.success(pending.done)
            }
          }}
        />
      )}
    </div>
  )
}
