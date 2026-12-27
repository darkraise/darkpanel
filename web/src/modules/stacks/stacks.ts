import { readAction } from "@/api/client"
import type { Status } from "@/components/visual/status"
import { lines, whole } from "@/lib/form"
import type { Review } from "@/lib/reviews"

// The reads of the stacks module as the page uses them. Times are RFC 3339,
// "" when there is none, and so is a commit.

export type FetchResult = "" | "ok" | "auth_failed" | "host_key_mismatch" | "timeout" | "unreachable"

export type Auth = "none" | "token" | "key"

export interface Stack {
  name: string
  repository: string
  branch: string
  subdirectory: string
  composeFiles: string[]
  auth: Auth
  pollMinutes: number
  healthWaitMinutes: number
  autoDeploy: boolean
  trusted: boolean
  hostKey?: string
  deployed: string
  head: string
  behind: number | null
  running: number | null
  containers: number | null
  fetchedAt: string
  fetchResult: FetchResult
  auto: { commit: string; result: "started" | "succeeded" | "failed" | "refused"; code: string; changeId: string } | null
}

export interface Commit {
  hash: string
  subject: string
  author: string
}

// Deploy is one row of the history. An undone deploy went back to from.
export interface Deploy {
  changeId: string
  actor: string
  from: string
  to: string
  result: string
  at: string
}

export interface StackDetail extends Stack {
  commits: Commit[]
  deploys: Deploy[]
  publicKey?: string
  hostKeyFingerprint?: string
  envNames: string[]
  credentials: boolean
}

export const stacksKey = (hostId: string, ...rest: string[]) => ["resource", hostId, "stacks", ...rest] as const

export const stackQuery = (hostId: string, name: string) => ({
  queryKey: stacksKey(hostId, "stack.get", name),
  queryFn: () => readAction<StackDetail>("stacks.stack.get", 1, { name }, hostId),
})

interface FetchAnswer {
  result: FetchResult
  deployed: string
  head: string
  commits: Commit[]
}

export const fetchStack = (hostId: string, name: string) => readAction<FetchAnswer>("stacks.stack.fetch", 1, { name }, hostId)

export const short = (commit: string) => commit.slice(0, 7)

// The most commits a read lists.
const MOST_BEHIND = 50

export const HOST_KEY_PINNED = "Host key pinned"

export const SIGN_IN: Record<Auth, string> = { none: "None (public repository)", token: "HTTPS user and token", key: "Deploy key (SSH)" }

// isSSH says whether a repository is read over SSH: ssh://user@host/path or
// user@host:path.
export const isSSH = (repository: string) => repository.startsWith("ssh://") || /^[^/]+@[^/]+:/.test(repository)

// gitHost is the server a repository is on.
export const gitHost = (repository: string) => /^(?:\w+:\/\/)?(?:[^@/]*@)?(\[[^\]]*\]|[^:/]+)/.exec(repository)?.[1] ?? repository

const NAME_CHARS = 40

// nameProblem is why name cannot be a new stack's.
export function nameProblem(name: string, stacks: Pick<Stack, "name">[]): string | undefined {
  if (name === "") return "Enter a name"
  if (!/^[a-z0-9-]+$/.test(name)) return "Use lower case letters, digits and hyphens"
  if (name.startsWith("-")) return "Start with a letter or a digit"
  if (name.length > NAME_CHARS) return `Use at most ${NAME_CHARS} characters`
  if (name.startsWith("darkpanel")) return "Names that start with darkpanel are Darkpanel's own"
  return stacks.some((s) => s.name === name) ? `${name} already exists` : undefined
}

// StackDraft is what the form of a new stack and that of an edit hold as typed.
export interface StackDraft {
  repository: string
  branch: string
  subdirectory: string
  composeFiles: string
  auth: string
  knownHosts: string
  pollMinutes: string
  healthWaitMinutes: string
  autoDeploy: boolean
}

export type StackField = Exclude<keyof StackDraft, "autoDeploy">

export const STACK_FIELDS: StackField[] = ["repository", "branch", "subdirectory", "composeFiles", "auth", "knownHosts", "pollMinutes", "healthWaitMinutes"]

const POLL = { min: 5, max: 24 * 60 }
const HEALTH = { min: 1, max: 30 }

// readDraft is what a draft's fields say, null for a number out of its range,
// and what is wrong with them. The host checks the rest.
export function readDraft(draft: StackDraft) {
  const values = {
    repository: draft.repository.trim(),
    branch: draft.branch.trim(),
    subdirectory: draft.subdirectory.trim(),
    composeFiles: lines(draft.composeFiles),
    knownHosts: draft.knownHosts.trim(),
    pollMinutes: whole(draft.pollMinutes, POLL.min, POLL.max),
    healthWaitMinutes: whole(draft.healthWaitMinutes, HEALTH.min, HEALTH.max),
  }
  const problems: Partial<Record<StackField, string>> = {
    ...(values.repository === "" && { repository: "Enter a repository" }),
    ...(values.branch === "" && { branch: "Enter a branch" }),
    ...(values.composeFiles.length === 0 && { composeFiles: "Enter at least one Compose file" }),
    ...(values.pollMinutes === null && { pollMinutes: `Use ${POLL.min} to ${POLL.max}` }),
    ...(values.healthWaitMinutes === null && { healthWaitMinutes: `Use ${HEALTH.min} to ${HEALTH.max}` }),
  }
  return { values, problems }
}

const ENV_RESERVED = "DARKPANEL_"

// envNameProblem and envValueProblem are why a pair cannot stand in a stack's
// .env file. The agent refuses the same, but only after the code was asked.
export function envNameProblem(name: string, others: string[]): string | undefined {
  if (name === "") return "Enter a name"
  if (!/^\w+$/.test(name)) return "Use letters, digits and underscores"
  if (/^\d/.test(name)) return "Start with a letter or an underscore"
  if (name.startsWith(ENV_RESERVED)) return `Names that start with ${ENV_RESERVED} are Darkpanel's own`
  return others.includes(name) ? `${name} is listed twice` : undefined
}

export const envValueProblem = (value: string) => (value.includes("'") || value.endsWith("\\") ? "Use no single quote, and no backslash at the end" : undefined)

// behindText says how the branch head stands to the deployed commit.
export function behindText({ deployed, head, behind }: Pick<Stack, "deployed" | "head" | "behind">): string {
  if (head === "") return "Not fetched yet"
  if (deployed === "") return "Ready to deploy"
  if (behind === null) return "Unknown"
  if (behind === 0) return head === deployed ? "Up to date" : "Branch moved back"
  return behind >= MOST_BEHIND ? `${MOST_BEHIND}+ behind` : `${behind} behind`
}

// isWaiting says whether the branch head is a commit the stack does not run.
export const isWaiting = (s: Pick<Stack, "deployed" | "head">) => s.head !== "" && s.head !== s.deployed

interface FetchWords {
  status: Status
  label: string
  // Why a fetch failed or what to do about it.
  hint?: string
}

const FETCH: Record<FetchResult, FetchWords> = {
  "": { status: "off", label: "Not fetched yet" },
  ok: { status: "ok", label: "Fetched" },
  auth_failed: { status: "error", label: "Sign-in refused", hint: "The Git host did not accept this stack's sign-in." },
  host_key_mismatch: { status: "error", label: "Host key mismatch", hint: "The server showed another host key than the one this stack trusts." },
  timeout: { status: "warn", label: "Timed out", hint: "The fetch did not finish in time." },
  unreachable: { status: "warn", label: "Unreachable", hint: "The repository or its branch could not be read from this host." },
}

export const fetchWords = (result: FetchResult) => FETCH[result]

export const fetchFailed = (s: Pick<Stack, "fetchResult">) => FETCH[s.fetchResult].hint !== undefined

// unfetched says why a new stack's or a new key's first fetch read no branch.
export function unfetched({ repository, auth }: Pick<Stack, "repository" | "auth">, result: Exclude<FetchResult, "ok">): [title: string, text: string] {
  // The agent answers what it knows while another fetch of the stack runs.
  if (result === "") return ["Another fetch is running", "Try again when it has ended."]
  const { label, hint = "" } = FETCH[result]
  if (result !== "auth_failed") return [label, hint]
  const host = gitHost(repository)
  if (auth === "none") return [label, `${host} asks for a sign-in. For a private repository, set one with Edit.`]
  return [label, auth === "key" ? `${host} did not accept the key yet.` : `${host} did not accept the user and token.`]
}

// stoppedAt is the commit automatic deploys stopped at. A new branch head
// clears it, and so does a deploy by a person.
export function stoppedAt(s: Stack): Stack["auto"] {
  if (!s.autoDeploy || s.auto === null || s.auto.commit !== s.head) return null
  return s.auto.result === "failed" || s.auto.result === "refused" ? s.auto : null
}

export const autoDeploying = (s: Stack) => s.auto?.result === "started"

export function deployResult(d: Deploy): [Status, string] {
  if (d.result === "succeeded") return ["ok", "Deployed"]
  if (d.result === "undone") return ["off", "Undone"]
  // A first deploy that fails has no commit to go back to.
  return ["error", d.from === "" ? "Failed" : `Rolled back to ${short(d.from)}`]
}

export function deployRange(d: Deploy): string {
  if (d.from === "") return short(d.to)
  return d.result === "undone" ? `${short(d.to)} → ${short(d.from)}` : `${short(d.from)} → ${short(d.to)}`
}

// actorText names who deployed; me is the caller's id, and users the people
// the caller may list.
export function actorText(actor: string, me: string | undefined, users: { id: string; username: string }[]): string {
  if (actor === "system:auto-deploy") return "Auto-deploy"
  if (actor.startsWith("token:")) return "API token"
  if (!actor.startsWith("user:")) return actor
  const id = actor.slice("user:".length)
  return id === me ? "You" : (users.find((u) => u.id === id)?.username ?? "Another user")
}

export interface Violation {
  file: string
  service: string
  key: string
}

// violation reads one field error of a refusal by the untrusted stack policy:
// its JSON pointer is /services/<service>/<key>, or /<section>/<key> for a
// key of no service, and its message the file.
export function violation({ path, message }: { path: string; message: string }): Violation {
  const [section = "", name = "", key] = path.split("/").slice(1).map((p) => p.replace(/~1/g, "/").replace(/~0/g, "~"))
  if (section === "services" && key !== undefined) return { file: message, service: name, key }
  return { file: message, service: "—", key: name === "" || name.startsWith("[") ? section + name : `${section}.${name}` }
}

export const DEPLOY = "stacks.stack.deploy"

const waits = (s: Pick<Stack, "healthWaitMinutes">) => `waits up to ${s.healthWaitMinutes} min for health`

const UPDATE = "stacks.stack.update"

// needsCompose tells whether what a button asks for cannot be done while Compose cannot run.
export const needsCompose = (pick: StackPick) => typeof pick !== "string" && (pick.action === DEPLOY || pick.action === UPDATE)

export const deployOf = (s: Pick<Stack, "name" | "head" | "healthWaitMinutes">): Review => ({
  action: DEPLOY,
  title: `Deploy ${s.name} at ${short(s.head)}`,
  input: { name: s.name, commit: s.head },
  done: `${s.name} runs ${short(s.head)}`,
  doing: `Deploying: ${waits(s)}`,
})

const updateOf = (s: Stack): Review => ({
  action: UPDATE,
  title: `Update ${s.name}`,
  input: { name: s.name },
  done: `${s.name} updated`,
  doing: `Updating: ${waits(s)}`,
})

const untrustOf = ({ name }: Stack): Review => ({ action: "stacks.stack.untrust", title: `Stop trusting ${name}`, input: { name }, done: `${name} is no longer trusted` })

// stacksStatus is how the stacks of a host stand together: what went wrong first, then
// what waits for a deploy.
export function stacksStatus(stacks: Stack[]): { status: Status; label: string } | undefined {
  if (stacks.length === 0) return undefined
  const wrong = stacks.filter((s) => stoppedAt(s) !== null || fetchFailed(s) || (s.running !== null && s.containers !== null && s.running < s.containers)).length
  if (wrong > 0) return { status: "warn", label: wrong === 1 ? "1 needs attention" : `${wrong} need attention` }
  const waiting = stacks.filter((s) => isWaiting(s) || s.deployed === "").length
  if (waiting > 0) return { status: "info", label: `${waiting} to deploy` }
  return { status: "ok", label: "Up to date" }
}

// StackPick is what a stack's button or menu item asks for: a change, or what
// comes before one.
export type StackPick = Review | "check" | "secrets" | "rotate" | "trust" | "edit" | "delete"

// actionsOf lists what an operator, or an admin, can do with a stack.
export function actionsOf(s: Stack, admin: boolean): [label: string, pick: StackPick][] {
  const out: [string, StackPick][] = []
  if (s.head !== "") out.push(["Deploy", deployOf(s)])
  out.push(["Check now", "check"])
  if (s.deployed !== "") out.push(["Update", updateOf(s)])
  if (admin) out.push(["Edit secrets", "secrets"], ["Rotate key", "rotate"], s.trusted ? ["Untrust", untrustOf(s)] : ["Trust", "trust"], ["Edit", "edit"], ["Delete", "delete"])
  return out
}
