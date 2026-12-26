import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "darkraise-ui/components/sheet"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { ApiError, errorMessage, readAction } from "@/api/client"
import type { ComposeIssue, Host } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { ComposeIssueNote } from "@/components/compose-issue"
import { ReadState, Section, Truncated } from "@/components/section"
import { UpdatesWait } from "@/components/updates-wait"
import { StatusPill } from "@/components/visual/status-pill"
import { formatBytes } from "@/lib/format"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import { SHEET_BODY, SHEET_CELL, SHEET_HEAD, SHEET_ROW, SHEET_TABLE, STACKED_FRAME } from "@/lib/table"
import { windowText } from "@/lib/update-window"
import { databasesKey, engineText, inContainers, isUp, manageable, onHost, removeNeedsCompose, revealSuperuser, ROLE_STATUS, startNeedsCompose, stateText, type Instance, type InstanceDetail, type Review, type SuperuserSecret } from "./databases"
import { JoinNetwork } from "./join-network"
import { startOf } from "./reviews"

function ActionsHead() {
  return (
    <TableHead>
      <span className="sr-only">Actions</span>
    </TableHead>
  )
}

function DatabasesTable({ instance, detail, admin, onReview }: { instance: Instance; detail: InstanceDetail; admin: boolean; onReview: (r: Review) => void }) {
  if (detail.databases.length === 0) return <p className="text-sm text-muted-foreground">No databases yet.</p>
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Databases" className={SHEET_TABLE}>
        <TableHeader className={SHEET_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Size</TableHead>
            {admin && <ActionsHead />}
          </TableRow>
        </TableHeader>
        <TableBody className={SHEET_BODY}>
          {detail.databases.map(({ name, bytes }) => (
            <TableRow key={name} className={SHEET_ROW}>
              <TableCell data-label="Name" className={SHEET_CELL}>
                <span className="font-mono text-xs">
                  <Truncated text={name} width="28ch" />
                </span>
              </TableCell>
              <TableCell data-label="Size" className={`whitespace-nowrap ${SHEET_CELL}`}>
                {formatBytes(bytes)}
              </TableCell>
              {admin && (
                <TableCell className={manageable(name) ? SHEET_CELL : "@max-md:hidden"}>
                  {manageable(name) && (
                    <div className="flex w-full justify-end">
                      <Button
                        size="sm"
                        variant="ghost"
                        aria-label={`Drop database ${name}`}
                        onClick={() => onReview({ action: "databases.database.drop", title: `Drop database ${name}`, input: { name: instance.name, database: name }, done: `${name} dropped` })}
                      >
                        Drop
                      </Button>
                    </div>
                  )}
                </TableCell>
              )}
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

function UsersTable({ instance, detail, admin, onReview, onReset }: { instance: Instance; detail: InstanceDetail; admin: boolean; onReview: (r: Review) => void; onReset: (user: string) => void }) {
  if (detail.users.length === 0) return <p className="text-sm text-muted-foreground">No users yet.</p>
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Users" className={SHEET_TABLE}>
        <TableHeader className={SHEET_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Access</TableHead>
            {admin && <ActionsHead />}
          </TableRow>
        </TableHeader>
        <TableBody className={SHEET_BODY}>
          {detail.users.map(({ name, role, grants }) => {
            const managed = role === undefined && manageable(name)
            const mark = ROLE_STATUS[role ?? ""]
            return (
              <TableRow key={name} className={SHEET_ROW}>
                <TableCell data-label="Name" className={`h-auto py-1 ${SHEET_CELL}`}>
                  <div className="flex min-w-0 flex-col items-start gap-1 @max-md:items-end">
                    <span className="max-w-full font-mono text-xs">
                      <Truncated text={name} width="18ch" />
                    </span>
                    {mark !== undefined && <StatusPill status={mark[0]} label={mark[1]} />}
                  </div>
                </TableCell>
                <TableCell data-label="Access" className={`h-auto py-1 whitespace-normal ${SHEET_CELL}`}>
                  <span className="min-w-0 wrap-anywhere @max-md:text-right">{grants.length === 0 ? "No access" : grants.map((g) => `${g.database} (${g.access})`).join(", ")}</span>
                </TableCell>
                {admin && (
                  <TableCell className={managed ? SHEET_CELL : "@max-md:hidden"}>
                    {managed && (
                      <div className="flex w-full justify-end gap-1">
                        <Button size="sm" variant="ghost" aria-label={`Reset password of ${name}`} onClick={() => onReset(name)}>
                          Reset password
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          aria-label={`Drop user ${name}`}
                          onClick={() => onReview({ action: "databases.user.drop", title: `Drop user ${name}`, input: { name: instance.name, user: name }, done: `${name} dropped` })}
                        >
                          Drop
                        </Button>
                      </div>
                    )}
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

export interface InstanceSheetProps {
  hostId: string
  host: Host | undefined
  instance: Instance
  composeIssue: ComposeIssue | undefined
  operator: boolean
  admin: boolean
  // Whether a dialog stands above the sheet.
  covered: boolean
  onClose: () => void
  onReview: (review: Review) => void
  onForm: (kind: "database" | "user", detail: InstanceDetail) => void
  onRemove: () => void
  onReset: (user: string) => void
  onReveal: (secret: SuperuserSecret) => void
}

// InstanceSheet shows how to reach an instance, its databases and its users,
// and, to admins, what changes them (UI-5).
export function InstanceSheet({ hostId, host, instance, composeIssue, operator, admin, covered, onClose, onReview, onForm, onRemove, onReset, onReveal }: InstanceSheetProps) {
  const up = isUp(instance)
  const detail = useQuery({
    queryKey: databasesKey(hostId, "instance.get", instance.name),
    queryFn: () => readAction<InstanceDetail>("databases.instance.get", 1, { name: instance.name }, hostId),
    enabled: up,
  })
  const [revealing, setRevealing] = useState(false)
  const [revealError, setRevealError] = useState<string | null>(null)

  async function reveal() {
    setRevealing(true)
    setRevealError(null)
    try {
      onReveal(await revealSuperuser(hostId, instance.name))
    } catch (err) {
      // The caller closed the step-up dialog.
      if (!(err instanceof ApiError && err.code === "auth.step_up_required")) setRevealError(errorMessage(err))
    } finally {
      setRevealing(false)
    }
  }

  let content
  if (!up) {
    content = (
      <Section title="Databases and users">
        <p className="text-sm text-muted-foreground">
          {operator ? "The instance is not running. Start it to see its databases and users." : "The instance is not running, so its databases and users cannot be read."}
        </p>
      </Section>
    )
  } else if (detail.data !== undefined) {
    const read = detail.data
    const grantable = read.databases.some((d) => manageable(d.name))
    content = (
      <>
        <Section title="Databases">
          <DatabasesTable instance={instance} detail={read} admin={admin} onReview={onReview} />
          {admin && (
            <div>
              <Button size="sm" variant="outline" onClick={() => onForm("database", read)}>
                Add database
              </Button>
            </div>
          )}
        </Section>
        <Section title="Users">
          <UsersTable instance={instance} detail={read} admin={admin} onReview={onReview} onReset={onReset} />
          {admin && grantable && (
            <div>
              <Button size="sm" variant="outline" onClick={() => onForm("user", read)}>
                Add user
              </Button>
            </div>
          )}
          {admin && !grantable && <p className="text-xs text-muted-foreground">Add a database first; a user is given access to one.</p>}
        </Section>
      </>
    )
  }

  return (
    // The kit takes a dialog for one above the sheet only when it is rendered in
    // the sheet's content; without this one Escape would close both. The code
    // dialog of Reveal is such a one too.
    <Sheet open onOpenChange={(open) => (open || covered || revealing ? undefined : onClose())}>
      <SheetContent side="end" className="w-full sm:max-w-2xl">
        <SheetHeader>
          <SheetTitle tabIndex={-1} {...{ [FALLBACK_FOCUS]: "" }}>
            {instance.name}
          </SheetTitle>
          <SheetDescription>{`${engineText(instance)}, ${stateText(instance)}`}</SheetDescription>
        </SheetHeader>
        <SheetBody className="flex flex-col gap-6">
          {!up && operator && (
            <>
              <ComposeIssueNote issue={composeIssue} />
              <div className="flex flex-wrap gap-2">
                <Button disabled={composeIssue !== undefined && startNeedsCompose(instance)} onClick={() => onReview(startOf(instance.name))}>
                  Start
                </Button>
                {admin && (
                  <Button variant="outline" disabled={composeIssue !== undefined && removeNeedsCompose(instance)} onClick={onRemove}>
                    Remove
                  </Button>
                )}
              </div>
            </>
          )}
          <Section title="Connection">
            <dl className="grid grid-cols-[8rem_1fr] gap-y-1 text-sm">
              <dt className="text-muted-foreground">From containers</dt>
              <dd className="font-mono text-xs leading-5 wrap-anywhere">{inContainers(instance)}</dd>
              <dt className="text-muted-foreground">From the host</dt>
              <dd className={onHost(instance) === null ? undefined : "font-mono text-xs leading-5"}>{onHost(instance) ?? "Not published"}</dd>
            </dl>
            <JoinNetwork />
            {admin && (
              <>
                <div>
                  <BusyButton size="sm" variant="outline" busy={revealing} onClick={() => void reveal()}>
                    Reveal superuser password
                  </BusyButton>
                </div>
                <p className="text-xs text-muted-foreground">Reveal asks for your authenticator code first.</p>
              </>
            )}
            {revealError !== null && (
              <Alert variant="destructive" role="alert">
                <AlertDescription>{`Couldn't reveal the superuser password: ${revealError}`}</AlertDescription>
              </Alert>
            )}
          </Section>
          {up && <ReadState what="the databases and users" read={detail} />}
          {content}
          <Section title="Automatic updates">
            <p className="text-sm">{windowText(instance.update.autoUpdateStart, instance.update.autoUpdateEnd)}</p>
            {instance.update.autoUpdateStart !== "" && <UpdatesWait host={host} />}
          </Section>
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
