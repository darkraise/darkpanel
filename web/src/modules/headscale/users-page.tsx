import { useState } from "react"
import { Users } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { FormDialog, TextField } from "@/components/form-dialog"
import { Truncated } from "@/components/section"
import { SectionHeader } from "@/components/visual/section-header"
import { formatDay } from "@/lib/format"
import { useFormPlan } from "@/lib/form-plan"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { useServerReviews, useUsers, type ServerReview } from "./headscale"
import { deleteUserOf, inUse, userNameProblem } from "./manage"
import { AT_ONCE, ListState, More, ReviewServer, type OfServer } from "./parts"
import type { Server, User } from "./types"

const CREATE = "headscale.user.create"

interface NewUserProps {
  server: Server
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: ServerReview) => void
}

function NewUser({ server: { hostId }, hidden, onCancel, onReview }: NewUserProps) {
  const [name, setName] = useState("")
  const [submitted, setSubmitted] = useState(false)
  const plan = useFormPlan({
    action: CREATE,
    hostId,
    fields: ["name"],
    onPlanned: (made, input) => onReview({ hostId, agent: true, action: CREATE, title: `Add the user ${name}`, input, plan: made, done: `${name} is a user now` }),
  })
  const problem = userNameProblem(name)
  return (
    <FormDialog
      title="New user"
      description="Users own laptops and phones. Servers need none."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, problem === undefined ? { name } : null)
      }}
    >
      <TextField
        id="hs-user-name"
        label="Name"
        value={name}
        error={(submitted ? problem : undefined) ?? plan.refused.name}
        note={`The access policy writes it ${name === "" ? "alice" : name}@.`}
        onChange={(typed) => {
          setName(typed.trim().toLowerCase())
          plan.forget()
        }}
      />
    </FormDialog>
  )
}

function UsersTable({ users, live, onDelete }: { users: User[]; live: boolean; onDelete: (user: User) => void }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Users" ref={focusableScroller("Users table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>In the policy</TableHead>
            <TableHead>Devices</TableHead>
            <TableHead>Created</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {users.map((user) => {
            const reason = inUse(user)
            const why = `hs-user-${user.id}-why`
            return (
              <TableRow key={user.id} className={STACKED_ROW}>
                <TableCell data-label="Name" className={`font-medium ${STACKED_CELL}`}>
                  <Truncated text={user.name} width="32ch" />
                </TableCell>
                <TableCell data-label="In the policy" className={STACKED_CELL}>
                  <span className="font-mono text-xs">{`${user.name}@`}</span>
                </TableCell>
                <TableCell data-label="Devices" className={`tabular-nums ${STACKED_CELL}`}>
                  {user.devices}
                </TableCell>
                <TableCell data-label="Created" className={`whitespace-nowrap tabular-nums ${STACKED_CELL}`}>
                  {formatDay(user.createdAt, true)}
                </TableCell>
                <TableCell className={STACKED_CELL}>
                  <div className="flex w-full items-center justify-end gap-2">
                    {reason !== undefined && (
                      <span id={why} className="text-xs text-muted-foreground">
                        {reason}
                      </span>
                    )}
                    <Button className="text-destructive-text" size="sm" variant="outline" disabled={!live || reason !== undefined} aria-label={`Delete ${user.name}`} aria-describedby={reason === undefined ? undefined : why} onClick={() => onDelete(user)}>
                      Delete
                    </Button>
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

// UsersPage lists the people who own devices in the network of a server.
export function UsersPage({ server, live }: OfServer) {
  const list = useUsers(server.hostId, live)
  const [adding, setAdding] = useState(false)
  const [limit, setLimit] = useState(AT_ONCE)
  const close = () => setAdding(false)
  const reviews = useServerReviews(close)
  useFocusFallback(adding || reviews.review !== null)
  const users = list.data?.users ?? []
  const empty = list.data !== undefined && users.length === 0
  const add = (
    <Button disabled={!live} {...{ [FALLBACK_FOCUS]: "" }} onClick={() => setAdding(true)}>
      New user
    </Button>
  )
  return (
    <section aria-label="Users" className="flex min-w-0 flex-col gap-4">
      <SectionHeader title="Users" actions={empty ? undefined : add} />
      <ListState what="the users" read={list} live={live} truncated={list.data?.truncated} />
      {empty && <EmptyState icon={<Users aria-hidden />} title="No users" description="Users own laptops and phones. Servers need none." action={add} />}
      {users.length > 0 && <UsersTable users={users.slice(0, limit)} live={live} onDelete={(user) => reviews.open(deleteUserOf(server, user))} />}
      <More limit={limit} of={users.length} thing="users" onMore={() => setLimit((n) => n + AT_ONCE)} />
      {adding && <NewUser server={server} hidden={reviews.review !== null} onCancel={close} onReview={reviews.open} />}
      <ReviewServer reviews={reviews} />
    </section>
  )
}
