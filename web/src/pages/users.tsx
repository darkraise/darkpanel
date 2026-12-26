import { useEffect, useRef, useState, type FormEvent } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { MoreHorizontal } from "lucide-react"
import { PageHeader } from "darkraise-ui/layout"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { SegmentGroup, SegmentGroupIndicator, SegmentGroupItem } from "darkraise-ui/components/segment-group"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { GROUPS_QUERY_KEY, USERS_QUERY_KEY, errorMessage, listGroups, listUsers, readAction } from "@/api/client"
import { backTo } from "@/lib/back-to"
import { useFocusFallback, useMenuDialogFocus } from "@/lib/return-focus"
import type { DirectoryUser, Grant, HostGroup, Invitation, Role, TailnetDevice } from "@/api/types"
import { ChangeDialog, type ChangeTarget } from "@/components/change-dialog"
import { TailnetDevicesTable } from "@/components/tailnet-devices-table"
import { FieldProblem } from "@/components/field-problem"
import { EMAIL, WRONG_EMAIL } from "@/lib/form"
import { usePageTitle } from "@/lib/page-title"
import { deviceName } from "@/lib/tailnet-devices"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { accessText, applied, draftOf, grantsOf, invitationOf, methodsText, type AccessDraft } from "@/lib/users"
import { AccessFields, InviteUser, LinkDialog } from "./invite-dialog"

const dayFormat = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" })

function stateText(user: DirectoryUser): string {
  if (user.disabled) return "Disabled"
  if (user.state !== "pending") return "Active"
  if (user.inviteExpiresAt === null) return "Invited"
  const expires = new Date(user.inviteExpiresAt)
  return expires.getTime() <= Date.now() ? "Invited, link expired" : `Invited, expires ${dayFormat.format(expires)}`
}

interface FormDialogue {
  kind: "role" | "access" | "identity"
  user: DirectoryUser
}

// The form that asked for a change stays mounted, hidden, with what was typed in it.
type Dialogue =
  | FormDialogue
  | { kind: "change"; user: DirectoryUser; title: string; target: ChangeTarget; input: Record<string, unknown>; link?: boolean; form?: FormDialogue }
  | { kind: "devices"; user: DirectoryUser }

function RowMenu({ user, onPick }: { user: DirectoryUser; onPick: (d: Dialogue) => void }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus(onPick)
  const simple = (title: string, name: string, link = false): Dialogue => ({
    kind: "change",
    user,
    title,
    target: { name, version: 1 },
    input: { username: user.username },
    link,
  })
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon" ref={trigger} aria-label={`Actions for ${user.username}`}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        <DropdownMenuItem onSelect={() => pick({ kind: "role", user })}>Change role</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => pick({ kind: "access", user })}>Edit access</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => pick({ kind: "identity", user })}>Edit sign-in links</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => pick({ kind: "devices", user })}>Tailscale devices</DropdownMenuItem>
        {(user.state === "pending" || !user.signIn.includes("password")) && (
          <DropdownMenuItem onSelect={() => pick(simple(`New enrollment link for ${user.username}`, "core.user.renew-invite", true))}>
            New enrollment link
          </DropdownMenuItem>
        )}
        {user.state === "pending" && (
          <DropdownMenuItem onSelect={() => pick(simple(`Cancel the invite of ${user.username}`, "core.user.cancel-invite"))}>Cancel invite</DropdownMenuItem>
        )}
        {user.disabled ? (
          <DropdownMenuItem onSelect={() => pick(simple(`Enable ${user.username}`, "core.user.enable"))}>Enable</DropdownMenuItem>
        ) : (
          user.state !== "pending" && <DropdownMenuItem onSelect={() => pick(simple(`Disable ${user.username}`, "core.user.disable"))}>Disable</DropdownMenuItem>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function userDevicesKey(username: string) {
  return ["user-tailnet-devices", username] as const
}

// DevicesDialog lists a user's remembered Tailscale devices. Its forget runs
// a change dialog of its own, so closing that leaves this one open: the
// page's focus fallback acts only when this dialog closes.
function DevicesDialog({ user, onClose }: { user: DirectoryUser; onClose: () => void }) {
  const client = useQueryClient()
  const key = userDevicesKey(user.username)
  const list = useQuery({
    queryKey: key,
    queryFn: () => readAction<{ devices: TailnetDevice[] }>("core.user.list-tailnet-devices", 1, { username: user.username }),
  })
  const [forgetting, setForgetting] = useState<TailnetDevice | null>(null)
  const [forgotten, setForgotten] = useState<string | null>(null)
  const title = useRef<HTMLHeadingElement>(null)
  return (
    <>
      <Dialog open onOpenChange={(next) => (next ? undefined : onClose())}>
        <DialogContent className="sm:max-w-3xl" aria-describedby={undefined}>
          <DialogHeader>
            <DialogTitle ref={title} tabIndex={-1} className="wrap-anywhere">{`Tailscale devices of ${user.username}`}</DialogTitle>
          </DialogHeader>
          <TailnetDevicesTable
            devices={list.data?.devices}
            isLoading={list.isPending}
            error={list.error}
            onForget={(d) => {
              setForgotten(null)
              setForgetting(d)
            }}
            forgotten={forgotten}
            emptyText={`${user.username} has no remembered devices.`}
            focusFallback={title}
          />
        </DialogContent>
      </Dialog>
      {forgetting !== null && (
        <ChangeDialog
          open
          onOpenChange={(next) => (next ? undefined : setForgetting(null))}
          title={`Forget device ${deviceName(forgetting)} of ${user.username}`}
          target={{ name: "core.user.forget-tailnet-device", version: 1 }}
          input={{ username: user.username, stableId: forgetting.stableId }}
          onApplied={(change) => {
            if (!applied(change)) return
            setForgotten(forgetting.stableId)
            void client.invalidateQueries({ queryKey: key })
            setForgetting(null)
          }}
        />
      )}
    </>
  )
}

// FormDialog collects an edit's input, then hands it to the change dialog.
function FormDialog({ title, description, hidden, onCancel, onSubmit, children }: { title: string; description: string; hidden: boolean; onCancel: () => void; onSubmit: () => void; children: React.ReactNode }) {
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    onSubmit()
  }
  return (
    <Dialog open={!hidden} onOpenChange={(next) => (next || hidden ? undefined : onCancel())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <form className="flex flex-col gap-4" noValidate onSubmit={submit}>
          {children}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onCancel}>
              Cancel
            </Button>
            <Button type="submit">Review change</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function RoleForm({ user, hidden, onCancel, onPlan }: { user: DirectoryUser; hidden: boolean; onCancel: () => void; onPlan: (role: Role) => void }) {
  const [role, setRole] = useState<Role>(user.role)
  return (
    <FormDialog title={`Change the role of ${user.username}`} description="An admin can do everything; a member only what its access grants." hidden={hidden} onCancel={onCancel} onSubmit={() => onPlan(role)}>
      <SegmentGroup value={role} onValueChange={(v) => setRole(v as Role)} aria-label="Role" variant="outline">
        <SegmentGroupIndicator />
        <SegmentGroupItem value="member">Member</SegmentGroupItem>
        <SegmentGroupItem value="admin">Admin</SegmentGroupItem>
      </SegmentGroup>
    </FormDialog>
  )
}

function AccessForm({ user, hidden, onCancel, onPlan }: { user: DirectoryUser; hidden: boolean; onCancel: () => void; onPlan: (grants: Grant[]) => void }) {
  const [draft, setDraft] = useState<AccessDraft>(() => draftOf(user.grants))
  return (
    <FormDialog
      title={`Edit the access of ${user.username}`}
      description={user.role === "admin" ? "This user is an admin: its access applies once it is a member." : "Pick the hosts this member may read or operate."}
      hidden={hidden}
      onCancel={onCancel}
      onSubmit={() => onPlan(grantsOf(draft))}
    >
      <AccessFields prefix="edit-access" value={draft} onChange={setDraft} />
    </FormDialog>
  )
}

function IdentityForm({ user, hidden, onCancel, onPlan }: { user: DirectoryUser; hidden: boolean; onCancel: () => void; onPlan: (email: string, tailnetLogin: string) => void }) {
  const emailField = useRef<HTMLInputElement>(null)
  const [email, setEmail] = useState(user.email)
  const [tailnet, setTailnet] = useState(user.tailnetLogin)
  const [problem, setProblem] = useState<string>()
  return (
    <FormDialog
      title={`Edit the sign-in links of ${user.username}`}
      description="An OIDC or Tailscale sign-in reaches this user when its address or login matches."
      hidden={hidden}
      onCancel={onCancel}
      onSubmit={() => {
        const reachable = email.trim() === "" || EMAIL.test(email.trim())
        setProblem(reachable ? undefined : WRONG_EMAIL)
        if (reachable) onPlan(email.trim(), tailnet.trim())
        else emailField.current?.focus()
      }}
    >
      <div className="flex flex-col gap-2">
        <Label htmlFor="identity-email">Email</Label>
        <Input
          ref={emailField}
          id="identity-email"
          type="email"
          value={email}
          autoComplete="off"
          aria-invalid={problem !== undefined}
          aria-describedby={problem === undefined ? undefined : "identity-email-error"}
          onChange={(e) => setEmail(e.target.value)}
        />
        <FieldProblem id="identity-email-error" text={problem} />
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="identity-tailnet">Tailnet login</Label>
        <Input id="identity-tailnet" value={tailnet} autoComplete="off" onChange={(e) => setTailnet(e.target.value)} />
      </div>
    </FormDialog>
  )
}

function UsersTable({ users, groups, onPick }: { users: DirectoryUser[]; groups: HostGroup[] | undefined; onPick: (d: Dialogue) => void }) {
  return (
    <div className={STACKED_FRAME}>
      <Table className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Username</TableHead>
            <TableHead>Role</TableHead>
            <TableHead>Access</TableHead>
            <TableHead>Sign-in methods</TableHead>
            <TableHead>State</TableHead>
            <TableHead className="w-10">
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {users.map((u) => {
            const access = accessText(u, groups)
            return (
              <TableRow className={STACKED_ROW} key={u.id} data-username={u.username} tabIndex={-1}>
                <TableCell data-label="Username" className={`max-w-48 font-medium whitespace-normal wrap-anywhere ${STACKED_CELL}`}>{u.username}</TableCell>
                <TableCell data-label="Role" className={STACKED_CELL}>
                  <Badge variant={u.role === "admin" ? "default" : "secondary"}>{u.role === "admin" ? "Admin" : "Member"}</Badge>
                </TableCell>
                <TableCell data-label="Access" className={`max-w-72 whitespace-normal wrap-anywhere ${STACKED_CELL}`}>
                  {access}
                </TableCell>
                <TableCell data-label="Sign-in methods" className={`whitespace-normal ${STACKED_CELL}`}>{methodsText(u.signIn)}</TableCell>
                <TableCell data-label="State" className={STACKED_CELL}>{stateText(u)}</TableCell>
                <TableCell data-label="Actions" className={STACKED_CELL}>
                  <RowMenu user={u} onPick={onPick} />
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}

function focusRow(username: string): boolean {
  const row = document.querySelector<HTMLElement>(`tr[data-username="${CSS.escape(username)}"]`)
  row?.focus()
  return row !== null
}

export function UsersPage() {
  usePageTitle("Users")
  const client = useQueryClient()
  const users = useQuery({ queryKey: USERS_QUERY_KEY, queryFn: listUsers })
  const groups = useQuery({ queryKey: GROUPS_QUERY_KEY, queryFn: listGroups })
  const [dialogue, setDialogue] = useState<Dialogue | null>(null)
  useFocusFallback(dialogue !== null)
  const [link, setLink] = useState<{ username: string; invitation: Invitation } | null>(null)
  const focusUser = useRef<string | null>(null)
  const [focusTick, setFocusTick] = useState(0)

  // The row of an invited or renewed user takes focus once the list holds
  // it: the dialogs that led there all closed, and their openers are gone.
  useEffect(() => {
    if (focusUser.current !== null && focusRow(focusUser.current)) focusUser.current = null
  }, [focusTick, users.data])

  function focusLater(username: string | null) {
    focusUser.current = username
    setFocusTick((n) => n + 1)
  }

  function plan(form: FormDialogue, title: string, name: string, input: Record<string, unknown>) {
    const user = form.user
    setDialogue({ kind: "change", user, title, target: { name, version: 1 }, input: { username: user.username, ...input }, form })
  }

  let body
  if (users.isPending) {
    body = (
      <div className="flex flex-col gap-2" role="status" aria-label="Loading the users">
        <Skeleton className="h-8 w-full" />
        <Skeleton className="h-8 w-full" />
        <Skeleton className="h-8 w-2/3" />
      </div>
    )
  } else if (users.isError) {
    body = (
      <Alert variant="destructive" role="alert">
        <AlertDescription className="flex flex-col items-start gap-2">
          <span>{`Couldn't load users: ${errorMessage(users.error)}`}</span>
          <Button size="sm" variant="outline" onClick={() => void users.refetch()}>
            Retry
          </Button>
        </AlertDescription>
      </Alert>
    )
  } else {
    body = (
      <>
        <UsersTable users={users.data.users} groups={groups.data?.groups} onPick={setDialogue} />
        <p className="mt-3 text-xs text-muted-foreground">
          Only root on the controller's host deletes a user: <code className="font-mono">{"darkpanel user delete --username <name>"}</code>
        </p>
      </>
    )
  }

  const close = () => setDialogue(null)
  const form = dialogue?.kind === "change" ? dialogue.form : dialogue?.kind === "devices" ? undefined : dialogue
  const hidden = dialogue?.kind === "change"
  return (
    <>
      <PageHeader title="Users" description="People who sign in to this panel, and what they may do." actions={<InviteUser onDone={focusLater} />} />
      {body}
      {form?.kind === "role" && (
        <RoleForm user={form.user} hidden={hidden} onCancel={close} onPlan={(role) => plan(form, `Change the role of ${form.user.username}`, "core.user.set-role", { role })} />
      )}
      {form?.kind === "access" && (
        <AccessForm user={form.user} hidden={hidden} onCancel={close} onPlan={(grants) => plan(form, `Edit the access of ${form.user.username}`, "core.user.set-grants", { grants })} />
      )}
      {form?.kind === "identity" && (
        <IdentityForm
          user={form.user}
          hidden={hidden}
          onCancel={close}
          onPlan={(email, tailnetLogin) => plan(form, `Edit the sign-in links of ${form.user.username}`, "core.user.set-identity", { email, tailnetLogin })}
        />
      )}
      {dialogue?.kind === "devices" && <DevicesDialog user={dialogue.user} onClose={close} />}
      {dialogue?.kind === "change" && (
        <ChangeDialog
          open
          onOpenChange={(next) => (next ? undefined : close())}
          title={dialogue.title}
          target={dialogue.target}
          input={dialogue.input}
          onBack={backTo(dialogue.form, setDialogue)}
          onApplied={(change) => {
            if (!applied(change)) return
            void client.invalidateQueries({ queryKey: USERS_QUERY_KEY })
            const inv = dialogue.link === true ? invitationOf(change) : null
            if (inv !== null) {
              setLink({ username: dialogue.user.username, invitation: inv })
              setDialogue(null)
            }
          }}
        />
      )}
      <LinkDialog
        username={link?.username ?? ""}
        invitation={link?.invitation ?? null}
        onClose={() => {
          const name = link?.username ?? null
          setLink(null)
          focusLater(name)
        }}
      />
    </>
  )
}
