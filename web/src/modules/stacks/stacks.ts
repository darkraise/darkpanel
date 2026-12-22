import type { Status } from "@/components/visual/status"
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

export const short = (commit: string) => commit.slice(0, 7)

// The most commits a read lists.
const MOST_BEHIND = 50

export const HOST_KEY_PINNED = "Host key pinned"

export const SIGN_IN: Record<Auth, string> = { none: "None (public repository)", token: "HTTPS user and token", key: "Deploy key (SSH)" }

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

const waits = (s: Stack) => `waits up to ${s.healthWaitMinutes} min for health`

export const deployOf = (s: Stack): Review => ({
  action: DEPLOY,
  title: `Deploy ${s.name} at ${short(s.head)}`,
  input: { name: s.name, commit: s.head },
  done: `${s.name} runs ${short(s.head)}`,
  doing: `Deploying: ${waits(s)}`,
})

const updateOf = (s: Stack): Review => ({
  action: "stacks.stack.update",
  title: `Update ${s.name}`,
  input: { name: s.name },
  done: `${s.name} updated`,
  doing: `Updating: ${waits(s)}`,
})

const untrustOf = ({ name }: Stack): Review => ({ action: "stacks.stack.untrust", title: `Stop trusting ${name}`, input: { name }, done: `${name} is no longer trusted` })

// StackPick is what a stack's button or menu item asks for: a change, or what
// comes before one.
export type StackPick = Review | "check" | "trust" | "edit" | "delete"

// actionsOf lists what an operator, or an admin, can do with a stack.
export function actionsOf(s: Stack, admin: boolean): [label: string, pick: StackPick][] {
  const out: [string, StackPick][] = []
  if (s.head !== "") out.push(["Deploy", deployOf(s)])
  out.push(["Check now", "check"])
  if (s.deployed !== "") out.push(["Update", updateOf(s)])
  if (admin) out.push(s.trusted ? ["Untrust", untrustOf(s)] : ["Trust", "trust"], ["Edit", "edit"], ["Delete", "delete"])
  return out
}
