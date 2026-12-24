import { useEffect, useRef, useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { RotateCw } from "lucide-react"
import { Link } from "react-router"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "darkraise-ui/components/sheet"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { ApiError, listUsers, USERS_QUERY_KEY } from "@/api/client"
import type { ComposeIssue } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { ComposeIssueNote } from "@/components/compose-issue"
import { CopyField } from "@/components/secret-clipboard"
import { ReadState, Section, ShowMore, Truncated } from "@/components/section"
import { StatusPill } from "@/components/visual/status-pill"
import { formatAgo, formatTime } from "@/lib/format"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import { SHEET_BODY, SHEET_CELL, SHEET_HEAD, SHEET_ROW, SHEET_TABLE, STACKED_FRAME } from "@/lib/table"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"
import { actionsOf, actorText, autoDeploying, behindText, deployRange, deployResult, fetchWords, needsCompose, short, SIGN_IN, stackQuery, stacksKey, stoppedAt, type Commit, type Deploy, type Stack, type StackDetail, type StackPick } from "./stacks"

const FIRST_COMMITS = 10

function Commits({ commits }: { commits: Commit[] }) {
  const [all, setAll] = useState(false)
  const list = useRef<HTMLUListElement>(null)
  return (
    <>
      <ul ref={list} tabIndex={-1} aria-label="Commits waiting" className="flex flex-col gap-1 text-sm">
        {(all ? commits : commits.slice(0, FIRST_COMMITS)).map((c) => (
          <li key={c.hash} className="flex min-w-0 items-baseline gap-2">
            <span className="shrink-0 font-mono text-xs">{short(c.hash)}</span>
            <span className="min-w-0 flex-1 truncate" title={c.subject}>
              {c.subject}
            </span>
            <span className="shrink-0 text-muted-foreground">
              <Truncated text={c.author} width="16ch" />
            </span>
          </li>
        ))}
      </ul>
      {!all && commits.length > FIRST_COMMITS && (
        <ShowMore
          shown={FIRST_COMMITS}
          thing="commits"
          more
          onMore={() => {
            setAll(true)
            // The button goes, so the list takes the focus.
            list.current?.focus()
          }}
        />
      )}
    </>
  )
}

function DeploysTable({ deploys }: { deploys: Deploy[] }) {
  const { session } = useSession()
  const people = useQuery({ queryKey: USERS_QUERY_KEY, queryFn: listUsers, enabled: isAdmin(session) })
  if (deploys.length === 0) return <p className="text-sm text-muted-foreground">No deploys yet.</p>
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Deploy history" className={SHEET_TABLE}>
        <TableHeader className={SHEET_HEAD}>
          <TableRow>
            <TableHead>When</TableHead>
            <TableHead>By</TableHead>
            <TableHead>Commit</TableHead>
            <TableHead>Result</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={SHEET_BODY}>
          {deploys.map((d) => {
            const [status, label] = deployResult(d)
            return (
              <TableRow key={`${d.changeId} ${d.result}`} className={SHEET_ROW}>
                <TableCell data-label="When" className={`whitespace-nowrap ${SHEET_CELL}`}>
                  <Link to={`/changes/${encodeURIComponent(d.changeId)}`} className="underline underline-offset-4">
                    {formatTime(d.at)}
                  </Link>
                </TableCell>
                <TableCell data-label="By" className={SHEET_CELL}>
                  <span className="block max-w-[14ch] truncate" title={d.actor}>
                    {actorText(d.actor, session?.user.id, people.data?.users ?? [])}
                  </span>
                </TableCell>
                <TableCell data-label="Commit" className={`whitespace-nowrap ${SHEET_CELL}`}>
                  <span className="font-mono text-xs">{deployRange(d)}</span>
                </TableCell>
                <TableCell data-label="Result" className={SHEET_CELL}>
                  <StatusPill status={status} label={label} />
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}

function Access({ stack, operator }: { stack: StackDetail; operator: boolean }) {
  const { auth, credentials, hostKey, hostKeyFingerprint = "", publicKey = "" } = stack
  return (
    <Section title="Repository access">
      {/* Only who changes the stack has a use for its key (UX-1). */}
      {operator && publicKey !== "" && <CopyField id="stack-key" label="Deploy key" value={publicKey} />}
      <dl className="grid grid-cols-1 gap-x-6 gap-y-1 text-sm sm:grid-cols-[auto_1fr]">
        <dt className="text-muted-foreground">Sign-in</dt>
        <dd>{auth === "token" ? `${SIGN_IN.token}, ${credentials ? "stored" : "not stored yet"}` : SIGN_IN[auth]}</dd>
        {hostKey !== undefined && (
          <>
            <dt className="text-muted-foreground">{hostKey}</dt>
            <dd className={hostKeyFingerprint === "" ? undefined : "font-mono text-xs leading-5 wrap-anywhere"}>{hostKeyFingerprint === "" ? "Known after the first fetch" : hostKeyFingerprint}</dd>
          </>
        )}
      </dl>
    </Section>
  )
}

export interface StackSheetProps {
  hostId: string
  // The stack's row, shown until the sheet has read more.
  stack: Stack
  composeIssue: ComposeIssue | undefined
  operator: boolean
  admin: boolean
  // Whether a dialog stands above the sheet.
  covered: boolean
  // Whether this page applied a deploy of the stack that still runs.
  deploying: boolean
  checking: boolean
  refreshMs: (busy: boolean) => number
  onClose: () => void
  onPick: (stack: Stack, pick: StackPick) => void
}

// StackSheet shows where a stack stands, its deploys and how its repository is
// read, and, by role, what changes it (UI-6).
export function StackSheet({ hostId, stack: row, composeIssue, operator, admin, covered, deploying, checking, refreshMs, onClose, onPick }: StackSheetProps) {
  const detail = useQuery({
    ...stackQuery(hostId, row.name),
    refetchInterval: (q) => refreshMs(deploying || (q.state.data !== undefined && autoDeploying(q.state.data))),
  })
  const client = useQueryClient()
  // A deleted stack leaves the list, which closes its sheet. The list may still
  // be on its way, after a delete, or not be asked for yet, after another user's.
  const gone = detail.error instanceof ApiError && detail.error.code === "not_found"
  useEffect(() => {
    if (gone) void client.invalidateQueries({ queryKey: stacksKey(hostId, "stack.list") }, { cancelRefetch: false })
  }, [client, gone, hostId])
  const stack: Stack = detail.data ?? row
  const { name, repository, branch, deployed, head, trusted, fetchResult, fetchedAt } = stack
  const stopped = stoppedAt(stack)
  const fetched = fetchWords(fetchResult)

  let content
  if (detail.data !== undefined) {
    const { commits, deploys, envNames } = detail.data
    content = (
      <>
        <Section title={deployed === "" ? "First deploy" : `Commits behind: ${behindText(stack)}`}>
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <StatusPill status={fetched.status} label={fetched.label} live />
            {fetchedAt !== "" && <span className="text-muted-foreground">{`Last fetch ${formatAgo(fetchedAt).toLowerCase()}`}</span>}
          </div>
          {fetched.hint !== undefined && <p className="text-sm">{fetched.hint}</p>}
          {deployed === "" && head !== "" && <p className="text-sm">{`Branch ${branch} is at ${short(head)}.`}</p>}
          {commits.length > 0 && <Commits commits={commits} />}
        </Section>
        <Section title="Deploy history">
          <DeploysTable deploys={deploys} />
        </Section>
        <Access stack={detail.data} operator={operator} />
        <Section title="Secrets">
          {envNames.length === 0 ? (
            <p className="text-sm text-muted-foreground">No env values stored.</p>
          ) : (
            <>
              <ul aria-label="Env values" className="flex flex-wrap gap-1">
                {envNames.map((n) => (
                  <li key={n} className="min-w-0">
                    <Badge variant="outline" className="max-w-full font-mono text-xs">
                      <Truncated text={n} width="28ch" />
                    </Badge>
                  </li>
                ))}
              </ul>
              <p className="text-xs text-muted-foreground">Values are never shown again after you save.</p>
            </>
          )}
        </Section>
      </>
    )
  }

  return (
    // The kit takes a dialog for one above the sheet only when it is rendered in
    // the sheet's content; without this one Escape would close both.
    <Sheet open onOpenChange={(open) => (open || covered ? undefined : onClose())}>
      <SheetContent side="end" className="w-full sm:max-w-2xl">
        <SheetHeader>
          <SheetTitle tabIndex={-1} className="px-7 wrap-anywhere sm:ps-0" {...{ [FALLBACK_FOCUS]: "" }}>
            {name}
          </SheetTitle>
          <SheetDescription className="wrap-anywhere">{`${repository}, branch ${branch}`}</SheetDescription>
        </SheetHeader>
        <SheetBody className="flex flex-col gap-6">
          {operator && (
            <>
              <ComposeIssueNote issue={composeIssue} />
              <div className="flex flex-wrap gap-2">
                {actionsOf(stack, admin).map(([label, pick], i) => (
                  <BusyButton
                    key={label}
                    variant={i === 0 ? "default" : "outline"}
                    disabled={composeIssue !== undefined && needsCompose(pick)}
                    busy={pick === "check" && checking}
                    onClick={() => onPick(stack, pick)}
                  >
                    {label}
                  </BusyButton>
                ))}
              </div>
            </>
          )}
          {trusted && (
            <div>
              <StatusPill status="warn" label="Trusted with root" />
            </div>
          )}
          {/* Out of the layout while empty, and not hidden: a live region shown together with its text is not reliably
              read out. */}
          <div role="status" aria-label="Deploy progress" aria-live="polite" className="empty:absolute">
            {(deploying || autoDeploying(stack)) && <StatusPill status="info" label={deploying ? "Deploying" : `Auto-deploy of ${short(stack.auto?.commit ?? "")} is running`} icon={RotateCw} />}
          </div>
          {stopped !== null && (
            <Alert variant="warning">
              <AlertTitle as="h3">{`Auto-deploy stopped at ${short(stopped.commit)}`}</AlertTitle>
              <AlertDescription>
                <p>{`The deploy ${stopped.result === "refused" ? "was refused" : "failed"}${stopped.code === "" ? "" : `: ${stopped.code}`}.`}</p>
                <p>A new commit or a deploy by hand starts it again.</p>
                {stopped.changeId !== "" && (
                  <Link to={`/changes/${encodeURIComponent(stopped.changeId)}`} className="underline underline-offset-4">
                    View change
                  </Link>
                )}
              </AlertDescription>
            </Alert>
          )}
          {!(gone && detail.data !== undefined) && <ReadState what="the stack" read={detail} />}
          {content}
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
