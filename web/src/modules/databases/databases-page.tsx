import { useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Database, MoreHorizontal } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { toast } from "darkraise-ui/components/sonner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { changeError, changeInProgress, changeQueryKey, errorMessage, HOSTS_QUERY_KEY, listHosts, readAction } from "@/api/client"
import type { Change } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { Loading, LoadError, SectionTitle } from "@/components/section"
import { InfoTip } from "@/components/visual/info-tip"
import { StatusPill } from "@/components/visual/status-pill"
import { takeChangeOutput, useChangeEnd } from "@/lib/change-output"
import { formatAgo, formatBytes } from "@/lib/format"
import { FALLBACK_FOCUS, useFocusFallback, useMenuDialogFocus } from "@/lib/return-focus"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { useCanOnHost } from "@/session/can"
import { databasesKey, engineText, healthStatus, isUp, onHost, stateStatus, type Instance, type InstanceDetail, type InstanceList, type KeptVolume, type NewSecret, type Review, type SuperuserSecret } from "./databases"
import { AddDatabaseForm, AddUserForm, AutoUpdateForm, CreateForm, RemoveForm } from "./forms"
import { InstanceSheet } from "./instance-sheet"
import { PasswordDialog, SuperuserDialog, type NewPassword } from "./password-dialog"
import { deleteVolumeOf, resetOf, restartOf, startOf, stopOf, updateOf } from "./reviews"

const SETTLING_REFRESH_MS = 5000
const IDLE_REFRESH_MS = 60_000

const settling = (i: Instance) => i.health === "starting" || i.state === "restarting"

type Form = { kind: "create" } | { kind: "updates" | "remove"; instance: Instance } | { kind: "database" | "user"; instance: Instance; detail: InstanceDetail }

type MenuPick = Review | "updates" | "remove"

// Applied is a change the page asked for, followed until it ends.
interface Applied {
  id: string
  review: Review
}

function Followed({ id, onEnd }: { id: string; onEnd: (change: Change) => void }) {
  useChangeEnd(id, onEnd)
  return null
}

function InstanceMenu({ instance, admin, onPick }: { instance: Instance; admin: boolean; onPick: (i: Instance, p: MenuPick) => void }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus((p: MenuPick) => onPick(instance, p))
  const { name } = instance
  const items: [string, MenuPick][] = isUp(instance)
    ? [
        ["Stop", stopOf(name)],
        ["Restart", restartOf(name)],
        ["Update", updateOf(name)],
      ]
    : [["Start", startOf(name)]]
  if (admin) items.push(["Automatic updates", "updates"], ["Remove", "remove"])
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for ${name}`}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        {items.map(([label, item]) => (
          <DropdownMenuItem key={label} onSelect={() => pick(item)}>
            {label}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function InstancesTable({ instances, operator, admin, onOpen, onPick }: { instances: Instance[]; operator: boolean; admin: boolean; onOpen: (name: string) => void; onPick: (i: Instance, p: MenuPick) => void }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Database instances" ref={focusableScroller("Database instances table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Engine</TableHead>
            <TableHead>State</TableHead>
            <TableHead>Size</TableHead>
            <TableHead>Loopback port</TableHead>
            <TableHead>Last dump</TableHead>
            {operator && (
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            )}
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {instances.map((i) => {
            const [status, label] = stateStatus(i)
            const health = healthStatus(i)
            return (
              <TableRow key={i.name} className={STACKED_ROW}>
                <TableCell data-label="Name" className={STACKED_CELL}>
                  <Button variant="link" className="h-auto justify-start p-0 font-mono text-xs" onClick={() => onOpen(i.name)}>
                    {i.name}
                  </Button>
                </TableCell>
                <TableCell data-label="Engine" className={`whitespace-nowrap ${STACKED_CELL}`}>
                  {engineText(i)}
                </TableCell>
                <TableCell data-label="State" className={STACKED_CELL}>
                  <div role="status" aria-live="polite" className="flex flex-wrap gap-1 @max-3xl:justify-end">
                    <StatusPill status={status} label={label} />
                    {health !== null && <StatusPill status={health[0]} label={health[1]} />}
                  </div>
                </TableCell>
                <TableCell data-label="Size" className={`whitespace-nowrap ${STACKED_CELL}`}>
                  {i.dataBytes !== null ? (
                    formatBytes(i.dataBytes)
                  ) : (
                    <span className="inline-flex items-center">
                      Unknown
                      {(i.dataBytesNote ?? "") !== "" && <InfoTip label={`Why the size of ${i.name} is unknown`}>{i.dataBytesNote}</InfoTip>}
                    </span>
                  )}
                </TableCell>
                <TableCell data-label="Loopback port" className={`whitespace-nowrap ${STACKED_CELL}`}>
                  {onHost(i) === null ? "Not published" : <span className="font-mono text-xs">{onHost(i)}</span>}
                </TableCell>
                <TableCell data-label="Last dump" className={`whitespace-nowrap ${STACKED_CELL}`}>
                  {i.lastDump === "" ? "Never" : formatAgo(i.lastDump)}
                </TableCell>
                {operator && (
                  <TableCell className={STACKED_CELL}>
                    <div className="flex w-full justify-end">
                      <InstanceMenu instance={i} admin={admin} onPick={onPick} />
                    </div>
                  </TableCell>
                )}
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}

function KeptVolumes({ volumes, onDelete }: { volumes: KeptVolume[]; onDelete?: (v: KeptVolume) => void }) {
  return (
    <section aria-labelledby="databases-kept" className="flex flex-col gap-3">
      <SectionTitle id="databases-kept" title="Kept data volumes" />
      <div className={STACKED_FRAME}>
        <Table aria-label="Kept data volumes" ref={focusableScroller("Kept data volumes table")} className={STACKED_TABLE}>
          <TableHeader className={STACKED_HEAD}>
            <TableRow>
              <TableHead>Volume</TableHead>
              <TableHead>Instance it blocks</TableHead>
              {onDelete !== undefined && (
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              )}
            </TableRow>
          </TableHeader>
          <TableBody className={STACKED_BODY}>
            {volumes.map((v) => (
              <TableRow key={v.name} className={STACKED_ROW}>
                <TableCell data-label="Volume" className={STACKED_CELL}>
                  <span className="min-w-0 font-mono text-xs @max-3xl:text-right">{v.name}</span>
                </TableCell>
                <TableCell data-label="Instance it blocks" className={STACKED_CELL}>
                  <span className="font-mono text-xs">{v.instance}</span>
                </TableCell>
                {onDelete !== undefined && (
                  <TableCell className={STACKED_CELL}>
                    <div className="flex w-full justify-end">
                      <Button size="sm" variant="outline" aria-label={`Delete ${v.name}`} onClick={() => onDelete(v)}>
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
    </section>
  )
}

// DatabasesPage is the Databases tab (UI-5): the host's instances, the sheet
// of one, and the data volumes removed instances left behind.
export function DatabasesPage({ hostId }: { hostId: string }) {
  const admin = useCanOnHost("admin")
  const operator = useCanOnHost("operate")
  const client = useQueryClient()
  const list = useQuery({
    queryKey: databasesKey(hostId, "instance.list"),
    queryFn: () => readAction<InstanceList>("databases.instance.list", 1, {}, hostId),
    refetchInterval: (q) => (q.state.data?.instances.some(settling) ? SETTLING_REFRESH_MS : IDLE_REFRESH_MS),
  })
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const hostName = hosts.data?.hosts.find((h) => h.id === hostId)?.name ?? hostId

  const [sheet, setSheet] = useState<string | null>(null)
  const [form, setForm] = useState<Form | null>(null)
  const [review, setReview] = useState<Review | null>(null)
  // The change the open ChangeDialog applied, and all that still run.
  const [shown, setShown] = useState<string | null>(null)
  const [running, setRunning] = useState<Applied[]>([])
  const [passwords, setPasswords] = useState<NewPassword[]>([])
  const [superuser, setSuperuser] = useState<{ instance: string; secret: SuperuserSecret } | null>(null)
  const opened = list.data?.instances.find((i) => i.name === sheet)
  // A password that comes while another dialog is open waits until it closes.
  const made = form === null && review === null && superuser === null ? passwords[0] : undefined
  const covered = form !== null || review !== null || superuser !== null || made !== undefined
  useFocusFallback(covered)
  useFocusFallback(opened !== undefined)

  async function take(change: string, of: { instance: string; user: string }) {
    let next: NewPassword
    try {
      next = { change, ...of, secret: await takeChangeOutput<NewSecret>(change) }
    } catch (err) {
      next = { change, ...of, secret: null, error: errorMessage(err) }
    }
    setPasswords((all) => (all.some((p) => p.change === change) ? all.map((p) => (p.change === change ? next : p)) : [...all, next]))
  }

  function closeReview() {
    setReview(null)
    setShown(null)
  }

  function ended({ id, review: of }: Applied, change: Change) {
    setRunning((all) => all.filter((a) => a.id !== id))
    void client.invalidateQueries({ queryKey: databasesKey(hostId) })
    const failure = changeError(change)
    if (failure !== null) {
      if (shown !== id) toast.error(`Failed: ${of.title}`, { description: failure })
      return
    }
    if (change.state !== "completed") return
    if (of.passwordOf === undefined) {
      toast(of.done)
      return
    }
    if (shown === id) {
      closeReview()
      setForm(null)
    }
    void take(id, of.passwordOf)
  }

  // leaveReview closes the ChangeDialog. A form comes back unless its change
  // went through or still runs.
  function leaveReview() {
    const change = shown === null ? undefined : client.getQueryData<Change>(changeQueryKey(shown))
    if (shown !== null && (change === undefined || changeError(change) === null)) {
      setForm(null)
      if (review !== null && (change === undefined || changeInProgress(change))) {
        toast(`Still running: ${review.title}`, { description: review.passwordOf === undefined ? undefined : "The password opens on this tab when it is ready." })
      }
    }
    closeReview()
  }

  function pick(instance: Instance, p: MenuPick) {
    if (p === "updates" || p === "remove") setForm({ kind: p, instance })
    else setReview(p)
  }

  const add = (
    <Button disabled={list.data === undefined} onClick={() => setForm({ kind: "create" })}>
      Add database instance
    </Button>
  )
  let body
  if (list.isPending) body = <Loading label="Loading the database instances" />
  else if (list.data === undefined) body = <LoadError what="the database instances" error={list.error} onRetry={() => void list.refetch()} />
  else {
    const { instances, keptVolumes } = list.data
    body = (
      <>
        {instances.length === 0 ? (
          <EmptyState icon={<Database aria-hidden />} title="No database instances yet" description="An instance is a PostgreSQL or MySQL container Darkpanel manages." action={admin ? add : undefined} />
        ) : (
          <>
            {admin && <div className="flex justify-end">{add}</div>}
            <InstancesTable instances={instances} operator={operator} admin={admin} onOpen={setSheet} onPick={pick} />
          </>
        )}
        {keptVolumes.length > 0 && <KeptVolumes volumes={keptVolumes} onDelete={admin ? (v) => setReview(deleteVolumeOf(v.name)) : undefined} />}
      </>
    )
  }

  const frame = { hostId, hidden: review !== null, onCancel: () => setForm(null), onReview: setReview }
  return (
    <div className="flex flex-col gap-6">
      <h2 className="sr-only" tabIndex={-1} {...(opened === undefined && { [FALLBACK_FOCUS]: "" })}>
        Databases
      </h2>
      {body}
      {opened !== undefined && (
        <InstanceSheet
          key={opened.name}
          hostId={hostId}
          instance={opened}
          operator={operator}
          admin={admin}
          covered={covered}
          onClose={() => setSheet(null)}
          onReview={setReview}
          onForm={(kind, detail) => setForm({ kind, instance: opened, detail })}
          onRemove={() => setForm({ kind: "remove", instance: opened })}
          onReset={(user) => setReview(resetOf(opened.name, user))}
          onReveal={(secret) => setSuperuser({ instance: opened.name, secret })}
        />
      )}
      {form?.kind === "create" && list.data !== undefined && <CreateForm {...frame} hostName={hostName} list={list.data} />}
      {form?.kind === "database" && <AddDatabaseForm {...frame} instance={form.instance} detail={form.detail} />}
      {form?.kind === "user" && <AddUserForm {...frame} instance={form.instance} detail={form.detail} />}
      {form?.kind === "updates" && <AutoUpdateForm {...frame} instance={form.instance} />}
      {form?.kind === "remove" && <RemoveForm {...frame} instance={form.instance} />}
      {review !== null && (
        <ChangeDialog
          open
          onOpenChange={(open) => (open ? undefined : leaveReview())}
          title={review.title}
          note={review.note}
          target={{ name: review.action, version: 1, hostId, module: "databases" }}
          input={review.input}
          plan={review.plan}
          onApplied={(change) => {
            setShown(change.id)
            setRunning((all) => [...all, { id: change.id, review }])
          }}
        />
      )}
      {running.map((a) => (
        <Followed key={a.id} id={a.id} onEnd={(change) => ended(a, change)} />
      ))}
      {superuser !== null && <SuperuserDialog {...superuser} onClose={() => setSuperuser(null)} />}
      {made !== undefined && (
        <PasswordDialog
          key={made.change}
          made={made}
          onRetry={() => take(made.change, { instance: made.instance, user: made.user })}
          onReset={() => {
            setPasswords((all) => all.slice(1))
            setReview(resetOf(made.instance, made.user))
          }}
          onClose={() => setPasswords((all) => all.slice(1))}
        />
      )}
    </div>
  )
}
