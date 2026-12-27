import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Database, MoreHorizontal } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { errorMessage, HOSTS_QUERY_KEY, listHosts, readAction } from "@/api/client"
import { ComposeIssueNote } from "@/components/compose-issue"
import { DeleteItem } from "@/components/delete-item"
import { ReviewDialog } from "@/components/review-dialog"
import { ReadState, SectionTitle } from "@/components/section"
import { OpenButton } from "@/components/text-link"
import { Empty } from "@/components/visual/empty"
import { InfoTip } from "@/components/visual/info-tip"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { takeChangeOutput } from "@/lib/change-output"
import { formatAgo, formatBytes } from "@/lib/format"
import { FALLBACK_FOCUS, useFocusFallback, useMenuDialogFocus } from "@/lib/return-focus"
import { useReviews } from "@/lib/reviews"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { useCanOnHost } from "@/session/can"
import { databasesKey, engineText, healthStatus, instancesStatus, isUp, onHost, removeNeedsCompose, startNeedsCompose, stateStatus, type Instance, type InstanceDetail, type InstanceList, type KeptVolume, type NewSecret, type Review, type SuperuserSecret } from "./databases"
import { AddDatabaseForm, AddUserForm, AutoUpdateForm, CreateForm, RemoveForm } from "./forms"
import { InstanceSheet } from "./instance-sheet"
import { PasswordDialog, SuperuserDialog, type NewPassword } from "./password-dialog"
import { deleteVolumeOf, resetOf, restartOf, startOf, stopOf, updateOf } from "./reviews"

const SETTLING_REFRESH_MS = 5000
const IDLE_REFRESH_MS = 60_000

const settling = (i: Instance) => i.health === "starting" || i.state === "restarting"

type Form = { kind: "create" } | { kind: "updates" | "remove"; instance: Instance } | { kind: "database" | "user"; instance: Instance; detail: InstanceDetail }

type MenuPick = Review | "updates" | "remove"

function InstanceMenu({ instance, admin, noCompose, onPick }: { instance: Instance; admin: boolean; noCompose: boolean; onPick: (i: Instance, p: MenuPick) => void }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus((p: MenuPick) => onPick(instance, p))
  const { name } = instance
  const items: [label: string, pick: MenuPick, needsCompose?: boolean][] = isUp(instance)
    ? [
        ["Stop", stopOf(name)],
        ["Restart", restartOf(name)],
        ["Update", updateOf(name), true],
      ]
    : [["Start", startOf(name), startNeedsCompose(instance)]]
  if (admin) items.push(["Automatic updates", "updates"], ["Remove", "remove", removeNeedsCompose(instance)])
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for ${name}`}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        {items.map(([label, item, needsCompose]) => {
          const Item = item === "remove" ? DeleteItem : DropdownMenuItem
          return (
            <Item key={label} disabled={noCompose && needsCompose === true} onSelect={() => pick(item)}>
              {label}
            </Item>
          )
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function InstancesTable({ instances, operator, admin, noCompose, onOpen, onPick }: { instances: Instance[]; operator: boolean; admin: boolean; noCompose: boolean; onOpen: (name: string) => void; onPick: (i: Instance, p: MenuPick) => void }) {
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
                  <OpenButton className="font-mono text-xs" onClick={() => onOpen(i.name)}>
                    {i.name}
                  </OpenButton>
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
                      <InstanceMenu instance={i} admin={admin} noCompose={noCompose} onPick={onPick} />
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
  const list = useQuery({
    queryKey: databasesKey(hostId, "instance.list"),
    queryFn: () => readAction<InstanceList>("databases.instance.list", 1, {}, hostId),
    refetchInterval: (q) => (q.state.data?.instances.some(settling) ? SETTLING_REFRESH_MS : IDLE_REFRESH_MS),
  })
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const host = hosts.data?.hosts.find((h) => h.id === hostId)
  const hostName = host?.name ?? hostId

  const [sheet, setSheet] = useState<string | null>(null)
  const [form, setForm] = useState<Form | null>(null)
  const [passwords, setPasswords] = useState<NewPassword[]>([])
  const [superuser, setSuperuser] = useState<{ instance: string; secret: SuperuserSecret } | null>(null)
  const reviews = useReviews<Review>({
    queryKey: databasesKey(hostId),
    onLeave: () => setForm(null),
    onCompleted: (id, { passwordOf }) => {
      if (passwordOf !== undefined) void take(id, passwordOf)
      return passwordOf !== undefined
    },
    later: ({ passwordOf }) => (passwordOf === undefined ? undefined : "The password opens on this tab when it is ready."),
  })
  const { review, open: setReview } = reviews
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

  function pick(instance: Instance, p: MenuPick) {
    if (p === "updates" || p === "remove") setForm({ kind: p, instance })
    else setReview(p)
  }

  const composeIssue = list.data?.composeIssue
  const add = (
    <Button disabled={list.data === undefined || composeIssue !== undefined} onClick={() => setForm({ kind: "create" })}>
      Add database instance
    </Button>
  )
  let body
  if (list.data !== undefined) {
    const { instances, keptVolumes } = list.data
    body = (
      <>
        {instances.length === 0 ? (
          <Empty icon={Database} title="No database instances yet" description="An instance is a PostgreSQL or MySQL container Darkpanel manages." action={admin ? add : undefined} />
        ) : (
          <InstancesTable instances={instances} operator={operator} admin={admin} noCompose={composeIssue !== undefined} onOpen={setSheet} onPick={pick} />
        )}
        {keptVolumes.length > 0 && <KeptVolumes volumes={keptVolumes} onDelete={admin ? (v) => setReview(deleteVolumeOf(v.name)) : undefined} />}
      </>
    )
  }

  const frame = { hostId, hidden: review !== null, onCancel: () => setForm(null), onReview: setReview }
  return (
    <div className="flex flex-col gap-6">
      <div role="group" aria-label="Databases" tabIndex={-1} className="rounded-md outline-none" {...(opened === undefined && { [FALLBACK_FOCUS]: "" })}>
        <SectionHeader
          icon={Database}
          title="Databases"
          status={instancesStatus(list.data?.instances ?? [])}
          actions={admin && (list.data?.instances.length ?? 0) > 0 ? add : undefined}
        />
      </div>
      <ReadState what="the database instances" read={list} />
      <ComposeIssueNote issue={composeIssue} />
      {body}
      {opened !== undefined && (
        <InstanceSheet
          key={opened.name}
          hostId={hostId}
          host={host}
          instance={opened}
          composeIssue={composeIssue}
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
      {form?.kind === "updates" && <AutoUpdateForm {...frame} host={host} instance={form.instance} />}
      {form?.kind === "remove" && <RemoveForm {...frame} instance={form.instance} />}
      <ReviewDialog reviews={reviews} hostId={hostId} module="databases" />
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
