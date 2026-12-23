import { useId, useState, type ReactNode } from "react"
import { Link } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { Container, KeyRound, RotateCw, Square, Trash2 } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { DialogFooter } from "darkraise-ui/components/dialog"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "darkraise-ui/components/tabs"
import { PageHeader } from "darkraise-ui/layout"
import { ApiError } from "@/api/client"
import type { Change, Plan, Scope } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { ChangeDialogBody } from "@/components/change-dialog"
import { TextField } from "@/components/form-dialog"
import { ReadState, Truncated } from "@/components/section"
import { Fact } from "@/components/visual/fact"
import { SectionHeader } from "@/components/visual/section-header"
import type { Status } from "@/components/visual/status"
import { StatusPill } from "@/components/visual/status-pill"
import { Stepper } from "@/components/visual/stepper"
import { formatAgo, formatClock, formatTime } from "@/lib/format"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, STACKED_WIDE_CELL } from "@/lib/table"
import type { Read } from "@/lib/use-failure"
import { containerState, type ImageUpdates } from "@/modules/docker/image-updates"
import { AutomaticUpdates, UpdatesFrame } from "@/modules/docker/updates"
import * as fx from "@/modules/m12-fixtures"
import { deployOf } from "@/modules/stacks/stacks"
import { HostScope, useCanOnHost } from "@/session/can"
import { Boards, Bubble, DialogFrame, PAGE, Tag, type Views } from "./frames"

// The boards of the registry sign-ins: the tab Registries of the Docker page, the form
// and its reviews, what Containers and Projects offer beside an image that its registry
// keeps back, and the way on from a change that failed for that reason. The tab, the form
// and the offers are drawn from the kit's parts and those the pages share.

const NOW = Date.parse(fx.m12Now)
const nothing = () => undefined

const nameOf = (registry: string) => (registry === "docker.io" ? "Docker Hub" : registry)

const loading: Read = { error: null, errorUpdatedAt: 0, isPending: true, isFetching: true, isLoadingError: false, isRefetchError: false, refetch: async () => ({ isError: false }) }
const failed: Read = { ...loading, error: new ApiError(503, "unavailable", "The controller is busy; try again"), errorUpdatedAt: 1, isPending: false, isFetching: false, isLoadingError: true }
const stale: Read = { ...failed, isLoadingError: false, isRefetchError: true }

// ---- The Docker page

const TABS = ["Containers", "Images", "Networks", "Volumes", "Projects", "Registries"] as const

// strip brings the chosen tab into sight where the tabs are wider than the screen, and
// tells the kit's fade at which end more of them follow.
function strip(list: HTMLDivElement | null) {
  if (list === null) return
  const chosen = list.querySelector<HTMLElement>("[aria-selected=true]")!
  list.scrollLeft = chosen.offsetLeft - (list.clientWidth - chosen.offsetWidth) / 2
  const mark = () => {
    list.toggleAttribute("data-overflow-start", list.scrollLeft > 1)
    list.toggleAttribute("data-overflow-end", list.scrollWidth - list.clientWidth - list.scrollLeft > 1)
  }
  mark()
  list.addEventListener("scroll", mark, { passive: true })
  return () => list.removeEventListener("scroll", mark)
}

function Docker({ tab, scope = "admin", children }: { tab: (typeof TABS)[number]; scope?: Scope; children: ReactNode }) {
  return (
    <HostScope value={scope}>
      <div className={PAGE}>
        <div className="flex flex-col gap-4">
          <SectionHeader icon={Container} title="Docker" status={{ status: "ok", label: "Running" }} />
          <Tabs value={tab}>
            <TabsList ref={strip} aria-label="Docker" className="dr-scroll-edges max-w-full justify-start overflow-x-auto">
              {TABS.filter((t) => t !== "Registries" || scope === "admin").map((t) => (
                <TabsTrigger key={t} value={t}>
                  {t}
                </TabsTrigger>
              ))}
            </TabsList>
            <TabsContent value={tab}>
              <div className="flex flex-col gap-4">{children}</div>
            </TabsContent>
          </Tabs>
        </div>
      </div>
    </HostScope>
  )
}

// ---- The tab Registries

// What a registry last answered to a sign-in: the pill, whether its time stands below
// it, and what follows.
const ANSWERS: Record<fx.M12SignIn["state"], { status: Status; label: string; timed?: boolean; lines?: string[] }> = {
  accepted: { status: "ok", label: "Accepted", timed: true },
  unchecked: {
    status: "off",
    label: "Not checked",
    lines: ["This registry takes any password, or did not say whether it looks at them.", "A wrong one shows only at a pull.", "Update checks may not work here."],
  },
  refused: { status: "error", label: "Refused", timed: true, lines: ["Not used while refused.", "A check asks again, every 15 minutes at most."] },
  unreadable: { status: "error", label: "Unreadable", lines: ["Darkpanel cannot read the stored password.", "Sign in again."] },
}

// Name cuts a text after two lines, which only the longest names need.
function Name({ text }: { text: string }) {
  return (
    <span title={text} className="line-clamp-2 max-w-[30ch] font-mono text-xs whitespace-normal wrap-break-word">
      {text}
    </span>
  )
}

function SignInRow({ registry, user, setAt, state, stateAt }: fx.M12SignIn) {
  const { status, label, timed = false, lines = [] } = ANSWERS[state]
  return (
    <TableRow className={STACKED_ROW}>
      <TableCell data-label="Registry" className={STACKED_CELL}>
        <div className="flex flex-col items-start gap-0.5 @max-3xl:items-end">
          {registry === "docker.io" && "Docker Hub"}
          <Name text={registry} />
        </div>
      </TableCell>
      <TableCell data-label="User" className={STACKED_CELL}>
        <Name text={user} />
      </TableCell>
      <TableCell data-label="Last answer" className={`min-w-40 whitespace-normal ${STACKED_WIDE_CELL}`}>
        <div className="flex flex-col items-start gap-1">
          <StatusPill status={status} label={label} />
          {[...(timed ? [formatAgo(stateAt, NOW)] : []), ...lines].map((line) => (
            <span key={line} className="text-xs text-muted-foreground">
              {line}
            </span>
          ))}
        </div>
      </TableCell>
      <TableCell data-label="Signed in" className={STACKED_CELL}>
        {formatAgo(setAt, NOW)}
      </TableCell>
      <TableCell className={STACKED_CELL}>
        <div className="flex flex-wrap gap-2 @max-3xl:w-full @max-3xl:justify-end">
          <Button size="sm" variant="outline" aria-label={`Replace the sign-in to ${nameOf(registry)}`}>
            <KeyRound aria-hidden />
            Replace
          </Button>
          <Button size="sm" variant="outline" aria-label={`Remove the sign-in to ${nameOf(registry)}`}>
            <Trash2 aria-hidden />
            Remove
          </Button>
        </div>
      </TableCell>
    </TableRow>
  )
}

function Registries({ signIns, read }: { signIns?: fx.M12SignIn[]; read?: Read }) {
  const add = <Button>Sign in to a registry</Button>
  let body
  if (signIns?.length === 0) {
    body = <EmptyState icon={<KeyRound aria-hidden />} title="No registry sign-ins" description="Public images need none. Sign in to pull private images on this host." action={add} />
  } else if (signIns !== undefined) {
    body = (
      <>
        <div className="flex justify-end">{add}</div>
        <div className={STACKED_FRAME}>
          <Table aria-label="Registry sign-ins" className={STACKED_TABLE}>
            <TableHeader className={STACKED_HEAD}>
              <TableRow>
                <TableHead>Registry</TableHead>
                <TableHead>User</TableHead>
                <TableHead>Last answer</TableHead>
                <TableHead>Signed in</TableHead>
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className={STACKED_BODY}>
              {signIns.map((s) => (
                <SignInRow key={s.registry} {...s} />
              ))}
            </TableBody>
          </Table>
        </div>
      </>
    )
  }
  return (
    <Docker tab="Registries">
      {read !== undefined && <ReadState what="the registry sign-ins" read={read} />}
      {body}
    </Docker>
  )
}

// ---- The form and its reviews

// What the token of a registry needs, in place of the note on the password.
const TOKENS: Record<string, string> = {
  "docker.io": "The token needs Repo Read-only: the default reads public images only.",
  "ghcr.io": "Use a classic token with the scope read:packages.",
  "registry.gitlab.com": "The token needs the scope read_registry.",
}

// The users whose password a registry's own program makes for a short time.
const LASTING: Record<string, string> = {
  AWS: "This password lasts 12 hours and is not renewed.",
  oauth2accesstoken: "This token lasts 60 minutes and is not renewed.",
}

interface FormProps {
  registry?: string
  user?: string
  password?: string
  // The well-known registry that is one letter away from the typed one.
  meant?: string
  // Whether the registry stands fixed, because its sign-in is replaced.
  replace?: boolean
  // Why an offer opened the form.
  why?: string
  errors?: { registry?: string; user?: string; password?: string }
  refused?: string
  // How many seconds the registry has at most, while it is asked.
  asking?: number
}

function Form({ registry = "", user = "", password = "", meant, replace = false, why, errors = {}, refused, asking }: FormProps) {
  const id = useId()
  const [typed, setTyped] = useState({ registry, user, password })
  const name = nameOf(registry)
  const goes = `The password is sent to ${name}.`
  return (
    <DialogFrame title={replace ? `Replace the sign-in to ${name}` : "Sign in to a registry"} description="Every pull and update check on this host uses it.">
      <form noValidate onSubmit={(e) => e.preventDefault()} className="contents">
        {why !== undefined && <p className="text-sm wrap-anywhere">{why}</p>}
        {replace ? (
          <div className="flex flex-col gap-2 text-sm">
            <span className="font-medium">Registry</span>
            <span className="font-mono text-xs wrap-anywhere">{registry}</span>
          </div>
        ) : (
          <TextField
            id={`${id}-registry`}
            label="Registry"
            value={typed.registry}
            error={errors.registry}
            note={registry === "" ? "What stands before the image's first slash; docker.io for Docker Hub" : meant === undefined ? goes : `Did you mean ${meant}? ${goes}`}
            onChange={(v) => setTyped({ ...typed, registry: v })}
          />
        )}
        <TextField id={`${id}-user`} label="User" value={typed.user} error={errors.user} note={LASTING[user]} onChange={(v) => setTyped({ ...typed, user: v })} />
        <TextField
          id={`${id}-password`}
          label="Password or token"
          secret
          value={typed.password}
          error={errors.password}
          note={TOKENS[registry] ?? "Never shown again after you save."}
          onChange={(v) => setTyped({ ...typed, password: v })}
        />
        <Alert role="note">
          <AlertDescription className="flex flex-col gap-1">
            <span>Whoever writes a stack or Compose file for this host can run every image it can read.</span>
            <span>That includes untrusted Git stacks.</span>
            <span>Use an account or token that reads only what this host needs.</span>
            {registry === "docker.io" && <span>Docker Hub counts the pulls and checks of all hosts with this account together.</span>}
          </AlertDescription>
        </Alert>
        {asking === undefined ? (
          <p className="text-xs text-muted-foreground">Darkpanel asks for your own sign-in code first, not the registry&apos;s.</p>
        ) : (
          <p role="status" className="text-sm">{`Asking ${name}, up to ${asking} s`}</p>
        )}
        {refused !== undefined && (
          <Alert variant="destructive" role="alert">
            <AlertDescription className="wrap-anywhere">{refused}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <Button type="button" variant="outline">
            Cancel
          </Button>
          <BusyButton type="submit" busy={asking !== undefined}>
            Review change
          </BusyButton>
        </DialogFooter>
      </form>
    </DialogFrame>
  )
}

// refusedAs is what the form shows of a refused plan.
function refusedAs({ typed, detail, errors }: fx.M12SignInRefusal) {
  return { registry: typed, errors: Object.fromEntries(errors.map((e) => [e.path.slice(1), e.message])), refused: errors.length === 0 ? detail : undefined }
}

// Answers are the words below the field Registry, one field for each.
function Answers({ refusals }: { refusals: fx.M12SignInRefusal[] }) {
  const id = useId()
  return (
    <div className="flex w-screen max-w-lg flex-col gap-4 border-y border-(--dialog-border) bg-(--dialog-fill) p-6 md:rounded-lg md:border">
      {refusals.map(({ typed, detail }, i) => (
        <TextField key={i} id={`${id}-${i}`} label="Registry" value={typed} error={detail} onChange={nothing} />
      ))}
    </div>
  )
}

function Review({ title, plan, busy = false }: { title: string; plan: Plan; busy?: boolean }) {
  const { action: name, version, hostId } = plan
  return (
    <DialogFrame title={title} description={`${name}/v${version} on host ${hostId}`}>
      <ChangeDialogBody target={{ name, version }} plan={plan} busy={busy} setBusy={nothing} close={nothing} />
    </DialogFrame>
  )
}

// ---- The offers beside images

const LACKS_ACCESS = "registry sign-in lacks access"
const OFFERS: Record<string, string> = {
  "needs registry sign-in": "Sign in",
  "registry sign-in refused": "Sign in again",
  [LACKS_ACCESS]: "Replace the sign-in",
}

function Standing({ status, label, of }: { status: Status; label: string; of?: fx.M12ImageRef }) {
  const admin = useCanOnHost("admin")
  const offer = OFFERS[of?.reason ?? ""]
  let below
  if (of?.retryAfter !== undefined) {
    below = <span className="text-xs text-muted-foreground">{Date.parse(of.retryAfter) <= NOW ? "Checking again" : `Asked again at ${formatClock(of.retryAfter)}`}</span>
  } else if (admin && of !== undefined && offer !== undefined) {
    below = (
      <Button size="sm" variant="outline" aria-label={`${offer} to ${nameOf(of.registry)}`}>
        {offer}
      </Button>
    )
  }
  return (
    <div className="flex min-w-0 flex-col items-start gap-1 wrap-anywhere @max-3xl:items-end">
      <StatusPill status={status} label={label} />
      {of?.reason === LACKS_ACCESS && <span className="text-xs text-muted-foreground">or there is no such image</span>}
      {below}
    </div>
  )
}

// Checked is a list under the bar of the last check, as both tabs have it.
function Checked({ updates, hint, children }: { updates: fx.M12ImageUpdates; hint?: string; children: ReactNode }) {
  const read = useQuery<ImageUpdates>({ queryKey: ["board", useId()], queryFn: () => updates, initialData: updates })
  return (
    <UpdatesFrame updates={{ data: updates, read, checking: false, check: nothing }} filter="all" onFilter={nothing} hint={hint}>
      {children}
    </UpdatesFrame>
  )
}

function Containers({ updates }: { updates: fx.M12ImageUpdates }) {
  const operator = useCanOnHost("operate")
  return (
    <Checked updates={updates} hint="Projects are updated in the Projects tab. Recreate any other container yourself.">
      <div className={STACKED_FRAME}>
        <Table aria-label="Docker containers" className={STACKED_TABLE}>
          <TableHeader className={STACKED_HEAD}>
            <TableRow>
              <TableHead>Name and project</TableHead>
              <TableHead>Image</TableHead>
              <TableHead>Updates</TableHead>
              <TableHead>State</TableHead>
              <TableHead>Ports</TableHead>
              <TableHead>Usage</TableHead>
              {operator && (
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              )}
            </TableRow>
          </TableHeader>
          <TableBody className={STACKED_BODY}>
            {updates.containers.map((c) => (
              <TableRow key={c.name} className={STACKED_ROW}>
                <TableCell data-label="Name" className={STACKED_CELL}>
                  <div className="flex flex-col items-start gap-0.5 @max-3xl:items-end">
                    <Link to="/" className="underline-offset-4 hover:underline">
                      <Truncated text={c.name} width="22ch" />
                    </Link>
                    <span className="text-xs text-muted-foreground">
                      <Truncated text={`${c.project} / ${c.name.replace(`${c.project}-`, "").replace(/-\d+$/, "")}`} width="24ch" />
                    </span>
                  </div>
                </TableCell>
                <TableCell data-label="Image" className={STACKED_CELL}>
                  <span className="font-mono text-xs">
                    <Truncated text={c.ref} width="24ch" />
                  </span>
                </TableCell>
                <TableCell data-label="Updates" className={`min-w-48 whitespace-normal ${STACKED_CELL}`}>
                  <Standing {...containerState(updates, c.name)} of={updates.references.find((r) => r.ref === c.ref)} />
                </TableCell>
                <TableCell data-label="State" className={STACKED_CELL}>
                  <StatusPill status="ok" label="running" />
                </TableCell>
                <TableCell data-label="Ports" className={STACKED_CELL}>
                  {c.name.includes("web") ? "8080→80/tcp" : "—"}
                </TableCell>
                <TableCell data-label="Usage" className={`min-w-36 whitespace-normal ${STACKED_CELL}`}>
                  0.4% · 30.0 MiB / 2.0 GiB
                </TableCell>
                {operator && (
                  <TableCell className={STACKED_CELL}>
                    <div className="flex gap-2 @max-3xl:flex-wrap">
                      {([["Stop", Square], ["Restart", RotateCw], ["Remove", Trash2]] as const).map(([verb, Icon]) => (
                        <Button key={verb} size="sm" variant="outline" aria-label={`${verb} ${c.name}`} disabled={verb === "Remove"}>
                          <Icon aria-hidden />
                          <span className="hidden @max-3xl:inline">{verb}</span>
                        </Button>
                      ))}
                    </div>
                  </TableCell>
                )}
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </Checked>
  )
}

function Project({ updates, project }: { updates: fx.M12ImageUpdates; project: fx.M12ProjectUpdate }) {
  const { project: name } = project
  const directory = `/var/lib/darkpanel-data/stacks/${name}`
  const containers = updates.containers.filter((c) => c.project === name).map((c) => c.name)
  const unknown = updates.references.filter((r) => r.status === "unknown" && r.projects.includes(name))
  const standings = unknown.map((of) => ({ of, label: of.reason in OFFERS ? `${nameOf(of.registry)}: ${of.reason}` : `Unknown: ${of.reason}` }))
  return (
    <section aria-label={`Project ${name}`}>
      <Card>
        <CardHeader>
          <CardTitle className="flex min-w-0 flex-wrap items-center gap-2">
            <span className="wrap-anywhere">{name}</span>
            <StatusPill status="ok" label={`${containers.length} of ${containers.length} running`} />
          </CardTitle>
          <CardDescription>
            {"Compose project of stack "}
            <Link to="/" className="wrap-anywhere underline underline-offset-4">
              {name}
            </Link>
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <div role="group" aria-label="Project details" className="flex flex-wrap gap-1">
            <Fact label="Directory" value={directory} mono />
            <Fact label="Compose files" value={`${directory}/compose.yaml`} mono />
            <Fact label="Env files" value="none" mono />
            <Fact label="Containers" value={containers.join(", ")} mono />
            <Fact label="Last run" value="never" />
          </div>
          <div role="status" aria-label={`Image updates of ${name}`} className="flex flex-wrap items-start gap-2 text-sm">
            {standings
              .filter((s, i) => standings.findIndex((o) => o.label === s.label) === i)
              .map(({ of, label }) => (
                <Standing key={label} status="warn" label={label} of={of} />
              ))}
          </div>
          <AutomaticUpdates hostId="" update={project} onChange={nothing} />
        </CardContent>
      </Card>
    </section>
  )
}

function Projects({ updates }: { updates: fx.M12ImageUpdates }) {
  return (
    <Checked updates={updates}>
      <ul aria-label="Compose projects" className="flex flex-col gap-4">
        {updates.projects.map((p) => (
          <li key={p.project}>
            <Project updates={updates} project={p} />
          </li>
        ))}
      </ul>
    </Checked>
  )
}

function Images({ updates, tab = "Containers", scope }: { updates: fx.M12ImageUpdates; tab?: "Containers" | "Projects"; scope?: Scope }) {
  return (
    <Docker tab={tab} scope={scope}>
      {tab === "Containers" ? <Containers updates={updates} /> : <Projects updates={updates} />}
    </Docker>
  )
}

// ---- The help after a failed change

const STEPS = [
  { id: "plan", label: "Plan" },
  { id: "confirm", label: "Confirm" },
  { id: "apply", label: "Apply" },
]

function FailedDeploy({ change, help = false }: { change: Change; help?: boolean }) {
  const { id, action, hostId, actor, createdAt, updatedAt } = change
  const { code, message } = change.error!
  const way = help && (
    <Link to="/" className="self-start text-sm underline underline-offset-4">
      Registry sign-ins
    </Link>
  )
  return (
    <>
      <Tag>the change dialog</Tag>
      <DialogFrame title={deployOf(fx.stacksBehind[0]!).title} description={`${action}/v1 on host ${hostId}`}>
        <Stepper steps={STEPS} current="apply" failed />
        <div className="flex flex-col gap-3">
          <div className="flex items-center gap-2">
            <span className="text-sm">State</span>
            <Badge variant="destructive">failed</Badge>
          </div>
          <Alert variant="destructive">
            <AlertDescription className="wrap-anywhere">{message}</AlertDescription>
          </Alert>
          {way}
          <Link to="/" className="text-sm underline-offset-4 hover:underline">
            View change
          </Link>
        </div>
        <DialogFooter>
          <Button variant="outline">Close</Button>
        </DialogFooter>
      </DialogFrame>
      <Tag>the change&apos;s page</Tag>
      <div className={PAGE}>
        <div>
          <PageHeader breadcrumbs={[{ label: "Audit log", href: "/audit" }, { label: id }]} title={`${action}/v1`} description={`Change ${id}`} />
          <div className="flex flex-col gap-4">
            <div className="flex flex-wrap items-center gap-x-6 gap-y-3">
              <StatusPill status="error" label="Failed" />
              <Stepper steps={STEPS} current="apply" failed />
            </div>
            <div className="flex flex-wrap gap-1">
              <Fact label="Class" value={change.class} />
              <Fact label="Host" value={hostId!} mono />
              <Fact label="Actor" value={actor} mono />
              <Fact label="Created" value={formatTime(createdAt)} />
              <Fact label="Updated" value={formatTime(updatedAt)} />
            </div>
            <Alert variant="destructive">
              <AlertDescription>
                <p>
                  <span className="font-mono">{code}</span>
                  {`: ${message}`}
                </p>
              </AlertDescription>
            </Alert>
            {way}
          </div>
        </div>
      </div>
    </>
  )
}

const TYPED = { user: "acme-bot", password: "x".repeat(40) }
const { password, noAddress, proxy, certificate, directory, fields, web, noHost, misspelt, full, worst, ...others } = fx.signInRefusals
const { registry: LONG_REGISTRY, user: LONG_USER } = fx.signInsWorst[0]!

const BOARDS: Record<string, Views> = {
  tab: {
    default: ["Tab: a sign-in in every state", <Registries signIns={fx.signInsDefault} />],
    empty: ["Tab: no sign-ins", <Registries signIns={[]} />],
    loading: ["Tab: loading", <Registries read={loading} />],
    error: ["Tab: the read failed", <Registries read={failed} />],
    stale: ["Tab: a later read failed", <Registries signIns={fx.signInsDefault.slice(0, 1)} read={stale} />],
    "old-agent": [
      "Tab: an agent that is too old",
      <Docker tab="Registries">
        <EmptyState icon={<KeyRound aria-hidden />} title="Agent too old" description="Update the agent on this host to use registry sign-ins." />
      </Docker>,
    ],
    worst: ["Tab: the worst case", <Registries signIns={fx.signInsWorst} />],
    viewer: ["Tab: a viewer, who has no such tab", <Images updates={fx.imagesRefused} scope="read" />],
  },
  form: {
    empty: ["Form: empty", <Form />],
    missing: ["Form: empty fields refused", <Form errors={{ registry: "Name the registry", user: "Enter the user", password: "Enter the password or token" }} />],
    hub: ["Form: Docker Hub", <Form registry="docker.io" user="acmebot" />],
    near: ["Form: a name one letter off", <Form registry="ghrc.io" meant="ghcr.io" />],
    offer: ["Form: opened from Sign in", <Form registry="ghcr.io" why="ghcr.io gives acme/shop-web:3.2 only to a signed-in account, or has no such image." />],
    "offer-refused": ["Form: opened from Sign in again", <Form replace registry="registry.gitlab.com" user="gitlab+deploy-token-17" why="registry.gitlab.com no longer accepts the stored sign-in." />],
    "offer-access": ["Form: opened from Replace the sign-in", <Form replace registry="docker.io" user="acmebot" why="The stored sign-in may not read acme/billing:2.1, or there is no such image." />],
    lasting: [
      "Form: a password that does not last",
      <>
        <Tag>Amazon ECR</Tag>
        <Form registry="123456789012.dkr.ecr.eu-central-1.amazonaws.com" user="AWS" />
        <Tag>Google, with an access token</Tag>
        <Form registry="europe-docker.pkg.dev" user="oauth2accesstoken" />
      </>,
    ],
    asking: [
      "Form: the registry is asked",
      <>
        <Tag>a registry that is known to look at passwords</Tag>
        <Form registry="ghcr.io" {...TYPED} asking={15} />
        <Tag>any other, which is asked about a made-up user as well</Tag>
        <Form registry="harbor.example.com" user="robot$deploy" password={TYPED.password} asking={30} />
      </>,
    ],
    refused: ["Form: a wrong password", <Form {...TYPED} {...refusedAs(password)} />],
    unreachable: ["Form: no such registry", <Form {...TYPED} {...refusedAs(noAddress)} />],
    proxy: ["Form: refused by a proxy", <Form {...TYPED} {...refusedAs(proxy)} />],
    certificate: ["Form: an untrusted certificate", <Form {...TYPED} {...refusedAs(certificate)} />],
    directory: ["Form: something on the host stands in the way", <Form {...TYPED} {...refusedAs(directory)} />],
    answers: [
      "Form: what else is said of a registry",
      <>
        <Tag>before it is asked</Tag>
        <Answers refusals={[web, noHost, misspelt, full]} />
        <Tag>once it was asked</Tag>
        <Answers refusals={Object.values(others)} />
      </>,
    ],
    fields: ["Form: every field refused", <Form user="acme:bot" password={TYPED.password} {...refusedAs(fields)} />],
    lines: ["Form: several lines pasted", <Form registry="ghcr.io" user="acme-bot" />],
    replace: ["Form: replace", <Form replace registry="ghcr.io" user="acme-bot" />],
    worst: ["Form: the worst case", <Form replace registry={LONG_REGISTRY} user={LONG_USER} password={TYPED.password} refused={worst.detail} />],
    review: ["Review: the first sign-in of a host", <Review title="Sign in to ghcr.io" plan={fx.registryPlans.first} />],
    "review-replace": ["Review: a sign-in that replaces another", <Review title="Sign in to Docker Hub" plan={fx.registryPlans.replace} />],
    "review-unchecked": [
      "Review: a sign-in that is not checked",
      <>
        <Tag>the registry takes any password</Tag>
        <Review title="Sign in to harbor.example.com" plan={fx.registryPlans.unchecked} />
        <Tag>it did not say</Tag>
        <Review title="Sign in to registry.internal.example:5000" plan={fx.registryPlans.silent} />
      </>,
    ],
    "review-asking": ["Review: the registry is asked once more", <Review title="Sign in to ghcr.io" plan={fx.registryPlans.first} busy />],
    "review-remove": ["Review: a removal", <Review title="Remove the sign-in to ghcr.io" plan={fx.registryPlans.signOut} />],
    "review-worst": ["Review: the worst case", <Review title={`Sign in to ${LONG_REGISTRY}`} plan={fx.registryPlans.worst} />],
    toasts: [
      "Review: words that pass by",
      <>
        <Bubble title="Signed in to ghcr.io" />
        <Bubble title="Sign-in to harbor.example.com stored, not checked" />
        <Bubble title="Sign-in to ghcr.io removed" />
      </>,
    ],
  },
  offer: {
    containers: ["Offer: containers", <Images updates={fx.imagesRefused} />],
    projects: ["Offer: projects", <Images updates={fx.imagesRefused} tab="Projects" />],
    "containers-again": ["Offer: containers, right after a sign-in to ghcr.io", <Images updates={fx.imagesAskedAgain} />],
    "projects-again": ["Offer: projects, right after a sign-in to ghcr.io", <Images updates={fx.imagesAskedAgain} tab="Projects" />],
    "containers-operator": ["Offer: containers, an operator", <Images updates={fx.imagesRefused} scope="operate" />],
    "projects-operator": ["Offer: projects, an operator", <Images updates={fx.imagesRefused} tab="Projects" scope="operate" />],
    "containers-worst": ["Offer: 200 containers", <Images updates={fx.imagesRefusedWorst} />],
    "projects-worst": ["Offer: projects with the longest names", <Images updates={fx.imagesRefusedWorst} tab="Projects" />],
  },
  help: {
    admin: ["Help: a failed deploy, an admin", <FailedDeploy change={fx.refusedDeploys.default} help />],
    operator: ["Help: a failed deploy, an operator", <FailedDeploy change={fx.refusedDeploys.default} />],
    "module-off": ["Help: a failed deploy, the Docker module off", <FailedDeploy change={fx.refusedDeploys.moduleOff} />],
  },
}

export const RegistryBoards = () => <Boards name="registry" title="Registry sign-in boards" boards={BOARDS} />
