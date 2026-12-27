import { useEffect, useRef, useState } from "react"
import { Link } from "react-router"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Layers, MoreHorizontal, RotateCw } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { toast } from "darkraise-ui/components/sonner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { changeInProgress, errorMessage, HOSTS_QUERY_KEY, listHosts, readAction, request } from "@/api/client"
import type { Change, ComposeIssue } from "@/api/types"
import { ComposeIssueNote } from "@/components/compose-issue"
import { DeleteItem } from "@/components/delete-item"
import { ReviewDialog } from "@/components/review-dialog"
import { ReadState, Truncated } from "@/components/section"
import { OpenButton } from "@/components/text-link"
import { UpdatesWait } from "@/components/updates-wait"
import { Empty } from "@/components/visual/empty"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { formatTime } from "@/lib/format"
import { FALLBACK_FOCUS, useFocusFallback, useMenuDialogFocus } from "@/lib/return-focus"
import { useReviews, type Review } from "@/lib/reviews"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { useCanOnHost } from "@/session/can"
import { RotatedKey } from "./access-dialog"
import { CreateFlow } from "./create-flow"
import { DeleteForm, EditForm, RotateForm, TrustForm } from "./forms"
import { PolicyRefusal } from "./policy-refusal"
import { SecretsForm } from "./secrets-form"
import { StackSheet } from "./stack-sheet"
import { actionsOf, autoDeploying, behindText, DEPLOY, deployOf, fetchFailed, fetchStack, fetchWords, isWaiting, needsCompose, short, stacksKey, stacksStatus, stoppedAt, type Stack, type StackPick } from "./stacks"

const DEPLOYING_REFRESH_MS = 5000
const IDLE_REFRESH_MS = 60_000

const refreshMs = (busy: boolean) => (busy ? DEPLOYING_REFRESH_MS : IDLE_REFRESH_MS)

type OnPick = (stack: Stack, pick: StackPick) => void

type Form = { kind: "add" } | { kind: Exclude<StackPick, Review | "check"> | "key"; stack: Stack }

function StackMenu({ stack, admin, noCompose, onPick }: { stack: Stack; admin: boolean; noCompose: boolean; onPick: OnPick }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus((p: StackPick) => onPick(stack, p))
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for ${stack.name}`}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        {actionsOf(stack, admin).map(([label, item]) => {
          const Item = item === "delete" ? DeleteItem : DropdownMenuItem
          return (
            // A check opens no dialog, so the menu gives the focus back itself.
            <Item key={label} disabled={noCompose && needsCompose(item)} onSelect={() => (item === "check" ? onPick(stack, item) : pick(item))}>
              {label}
            </Item>
          )
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

interface StacksTableProps {
  stacks: Stack[]
  operator: boolean
  admin: boolean
  noCompose: boolean
  isDeploying: (s: Stack) => boolean
  isChecking: (s: Stack) => boolean
  onOpen: (name: string) => void
  onPick: OnPick
}

function StacksTable({ stacks, operator, admin, noCompose, isDeploying, isChecking, onOpen, onPick }: StacksTableProps) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Stacks" ref={focusableScroller("Stacks table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Repository</TableHead>
            <TableHead>Branch</TableHead>
            <TableHead>Deployed</TableHead>
            <TableHead>Behind</TableHead>
            <TableHead>Auto-deploy</TableHead>
            <TableHead>Running</TableHead>
            {operator && (
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            )}
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {stacks.map((s) => (
            <TableRow key={s.name} className={STACKED_ROW}>
              <TableCell data-label="Name" className={STACKED_CELL}>
                <div className="flex flex-wrap items-center gap-x-2 gap-y-1 @max-3xl:justify-end">
                  <OpenButton className="font-mono text-xs" onClick={() => onOpen(s.name)}>
                    <Truncated text={s.name} width="22ch" />
                  </OpenButton>
                  {s.trusted && <StatusPill status="warn" label="Trusted with root" />}
                </div>
              </TableCell>
              <TableCell data-label="Repository" className={STACKED_CELL}>
                <span className="font-mono text-xs">
                  <Truncated text={s.repository} width="28ch" />
                </span>
              </TableCell>
              <TableCell data-label="Branch" className={STACKED_CELL}>
                <span className="font-mono text-xs">
                  <Truncated text={s.branch} width="16ch" />
                </span>
              </TableCell>
              <TableCell data-label="Deployed" className={`whitespace-nowrap ${STACKED_CELL}`}>
                <div role="status" aria-live="polite" className="flex flex-wrap items-center gap-1 @max-3xl:justify-end">
                  {s.deployed === "" ? "Not deployed" : <span className="font-mono text-xs">{short(s.deployed)}</span>}
                  {isDeploying(s) && <StatusPill status="info" label="Deploying" icon={RotateCw} />}
                </div>
              </TableCell>
              <TableCell data-label="Behind" className={`whitespace-nowrap ${STACKED_CELL}`}>
                <div role="status" aria-live="polite" className="flex flex-wrap items-center gap-1 @max-3xl:justify-end">
                  {isWaiting(s) ? <StatusPill status="info" label={behindText(s)} /> : behindText(s)}
                  {isChecking(s) ? (
                    <StatusPill status="info" label="Checking" icon={RotateCw} />
                  ) : (
                    fetchFailed(s) && <StatusPill status={fetchWords(s.fetchResult).status} label="Fetch failed" />
                  )}
                </div>
              </TableCell>
              <TableCell data-label="Auto-deploy" className={`whitespace-nowrap ${STACKED_CELL}`}>
                {stoppedAt(s) !== null ? <StatusPill status="warn" label="Stopped" /> : s.autoDeploy ? "On" : "Off"}
              </TableCell>
              <TableCell data-label="Running" className={`whitespace-nowrap ${STACKED_CELL}`}>
                {s.running === null ? "Unknown" : `${s.running} of ${s.containers}`}
              </TableCell>
              {operator && (
                <TableCell className={STACKED_CELL}>
                  <div className="flex w-full justify-end">
                    <StackMenu stack={s} admin={admin} noCompose={noCompose} onPick={onPick} />
                  </div>
                </TableCell>
              )}
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

const CHANGES_READ = 20

// StartedElsewhere says which changes of stacks run on the host that nobody applied on
// this page: a deploy waits for them. A change does not name its stack, but its page does
// say more.
function StartedElsewhere({ hostId, here }: { hostId: string; here: string[] }) {
  const changes = useQuery({
    queryKey: ["changes", hostId, "stacks"],
    queryFn: () => request<{ changes: Change[] }>("GET", `/api/v1/changes?hostId=${encodeURIComponent(hostId)}&limit=${CHANGES_READ}`),
  })
  const running = (changes.data?.changes ?? []).filter((c) => c.action.startsWith("stacks.") && changeInProgress(c) && !here.includes(c.id))
  return (
    <div role="status" aria-label="Changes started elsewhere" className="flex flex-col gap-1 empty:hidden">
      {running.map((c) => (
        <p key={c.id} className="flex flex-wrap items-center gap-2 text-sm">
          <StatusPill status="info" label={c.action === DEPLOY ? "A deploy is running" : "A change of a stack is running"} icon={RotateCw} />
          {`Started ${formatTime(c.createdAt)}`}
          <Link to={`/changes/${encodeURIComponent(c.id)}`} className="underline underline-offset-4">
            View change
          </Link>
        </p>
      ))}
    </div>
  )
}

// StacksPage is the Stacks tab (UI-6): the host's stacks and the sheet of one.
export function StacksPage({ hostId }: { hostId: string }) {
  const admin = useCanOnHost("admin")
  const operator = useCanOnHost("operate")
  const client = useQueryClient()
  const list = useQuery({
    queryKey: stacksKey(hostId, "stack.list"),
    queryFn: () => readAction<{ stacks: Stack[]; composeIssue?: ComposeIssue }>("stacks.stack.list", 1, {}, hostId),
    refetchInterval: (q) => refreshMs(q.state.data?.stacks.some(autoDeploying) === true),
  })
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const host = hosts.data?.hosts.find((h) => h.id === hostId)
  const hostName = host?.name ?? hostId

  const [sheet, setSheet] = useState<string | null>(null)
  const [form, setForm] = useState<Form | null>(null)
  const [checking, setChecking] = useState<string[]>([])
  const reviews = useReviews<Review>({ queryKey: stacksKey(hostId), onLeave: () => setForm(null) })
  const { review } = reviews
  const opened = list.data?.stacks.find((s) => s.name === sheet)
  const covered = form !== null || review !== null
  useFocusFallback(covered)
  useFocusFallback(opened !== undefined)

  // A fetch can outlast the page, and the next host's page tells nothing of it.
  const here = useRef(true)
  useEffect(() => {
    here.current = true
    return () => {
      here.current = false
    }
  }, [])

  async function check(name: string) {
    if (checking.includes(name)) return
    setChecking((all) => [...all, name])
    let tell: () => void
    try {
      const { result, deployed, head, commits } = await fetchStack(hostId, name)
      const { hint } = fetchWords(result)
      if (hint !== undefined) tell = () => toast.error(`Couldn't fetch ${name}`, { description: hint })
      else tell = () => toast(`${name} checked`, { description: behindText({ deployed, head, behind: commits.length }) })
    } catch (err) {
      tell = () => toast.error(`Couldn't fetch ${name}`, { description: errorMessage(err) })
    }
    if (!here.current) return
    tell()
    setChecking((all) => all.filter((n) => n !== name))
    void client.invalidateQueries({ queryKey: stacksKey(hostId) })
  }

  function pick(stack: Stack, p: StackPick) {
    if (p === "check") void check(stack.name)
    else if (typeof p === "string") setForm({ kind: p, stack })
    else reviews.open(p)
  }

  const deployingHere = (s: Stack) => reviews.running.some((r) => r.review.action === DEPLOY && r.review.input.name === s.name)

  const stacks = list.data?.stacks
  const composeIssue = list.data?.composeIssue
  const add = (
    <Button disabled={composeIssue !== undefined} onClick={() => setForm({ kind: "add" })}>
      Add stack
    </Button>
  )
  let body
  if (stacks?.length === 0) body = <Empty icon={Layers} title="No stacks yet" description="A stack deploys a Compose project from a Git repository." action={admin ? add : undefined} />
  else if (stacks !== undefined) {
    body = (
      <>
        <UpdatesWait host={host} />
        <StartedElsewhere hostId={hostId} here={[...reviews.running.map((r) => r.id), ...stacks.flatMap((s) => s.auto?.changeId ?? [])]} />
        <StacksTable stacks={stacks} operator={operator} admin={admin} noCompose={composeIssue !== undefined} isDeploying={(s) => deployingHere(s) || autoDeploying(s)} isChecking={(s) => checking.includes(s.name)} onOpen={setSheet} onPick={pick} />
      </>
    )
  }

  const closeForm = () => setForm(null)
  const frame = { hostId, hidden: review !== null, onCancel: closeForm, onReview: reviews.open }
  return (
    <div className="flex flex-col gap-6">
      <div role="group" aria-label="Stacks" tabIndex={-1} className="rounded-md outline-none" {...(opened === undefined && { [FALLBACK_FOCUS]: "" })}>
        <SectionHeader icon={Layers} title="Stacks" status={stacksStatus(stacks ?? [])} actions={admin && stacks !== undefined && stacks.length > 0 ? add : undefined} />
      </div>
      <ReadState what="the stacks" read={list} />
      <ComposeIssueNote issue={composeIssue} />
      {body}
      {opened !== undefined && (
        <StackSheet
          key={opened.name}
          hostId={hostId}
          stack={opened}
          composeIssue={composeIssue}
          operator={operator}
          admin={admin}
          covered={covered}
          deploying={deployingHere(opened)}
          checking={checking.includes(opened.name)}
          refreshMs={refreshMs}
          onClose={() => setSheet(null)}
          onPick={pick}
        />
      )}
      {form?.kind === "add" && (
        <CreateFlow
          hostId={hostId}
          hostName={hostName}
          stacks={stacks ?? []}
          hidden={review !== null}
          onClose={closeForm}
          onReview={reviews.open}
          onFetched={(made) => {
            closeForm()
            reviews.open(deployOf(made))
          }}
        />
      )}
      {form?.kind === "secrets" && <SecretsForm {...frame} stack={form.stack} />}
      {form?.kind === "rotate" && <RotateForm {...frame} stack={form.stack} onRotated={() => setForm({ kind: "key", stack: form.stack })} />}
      {form?.kind === "key" && <RotatedKey hostId={hostId} stack={form.stack} onClose={closeForm} />}
      {form?.kind === "trust" && <TrustForm {...frame} stack={form.stack} />}
      {form?.kind === "edit" && <EditForm {...frame} stack={form.stack} />}
      {form?.kind === "delete" && <DeleteForm {...frame} stack={form.stack} />}
      <ReviewDialog
        reviews={reviews}
        hostId={hostId}
        module="stacks"
        refusal={({ code, fields }) =>
          code === "stacks.restricted" && fields.length > 0 ? <PolicyRefusal fields={fields} change={review?.action === DEPLOY ? "deploy" : "update"} admin={admin} /> : null
        }
      />
    </div>
  )
}
