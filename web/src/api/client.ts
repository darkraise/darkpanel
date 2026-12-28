import type {
  Directory,
  EnrollmentStart,
  GroupList,
  Change,
  Effect,
  FieldError,
  HostList,
  ListenerState,
  ModuleAvailability,
  ObserveResult,
  Plan,
  Problem,
  ReleaseResult,
  RepairBody,
  RepairResult,
  Resolution,
  RolloutList,
  Session,
  SignInMethods,
  SignInSettings,
  TailscaleCodeStep,
  TailscaleMatch,
  Step,
  TokenList,
} from "./types"
import { presenceHeader } from "@/lib/presence"

const CSRF_HEADER = "X-CSRF-Token"

export const HOSTS_QUERY_KEY = ["hosts"] as const
export const ROLLOUTS_QUERY_KEY = ["rollouts"] as const
export const TOKENS_QUERY_KEY = ["tokens"] as const
export const USERS_QUERY_KEY = ["users"] as const
export const GROUPS_QUERY_KEY = ["groups"] as const
export const SIGN_IN_SETTINGS_QUERY_KEY = ["sign-in-settings"] as const
export const MONITORS_QUERY_KEY = ["monitors"] as const

// The query keys of one change; connectEvents invalidates them on the
// change and composite.step events.
export const changeQueryKey = (id: string) => ["change", id] as const
export const stepsQueryKey = (id: string) => ["steps", id] as const
export const effectsQueryKey = (id: string) => ["effects", id] as const

const UNSAFE_METHODS = new Set(["POST", "PUT", "PATCH", "DELETE"])
const UNREACHABLE = "The controller cannot be reached. Check that it is running."
const SUCCESSFUL_STATES = new Set(["completed", "confirmed", "pending"])
// A change ends in these states by a repair, an undo stopped at an accepted
// effect or a release: outcomes an operator chose, although a repaired or
// released change keeps the error it needed repair for.
const RESOLVED_STATES = new Set(["repaired", "kept", "abandoned"])
// A change in one of these states has not ended: an asynchronous apply
// answers with the change applying, and an undo with it undoing.
const IN_PROGRESS_STATES = new Set(["applying", "awaiting_confirmation", "undoing", "recovering", "releasing"])

export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly fields: FieldError[]
  readonly retryAfterSeconds: number | null

  constructor(status: number, code: string, message: string, fields: FieldError[] = [], retryAfterSeconds: number | null = null) {
    super(message)
    this.name = "ApiError"
    this.status = status
    this.code = code
    this.fields = fields
    this.retryAfterSeconds = retryAfterSeconds
  }
}

let csrfToken: string | null = null
let generation = 0
let unauthorizedHandler: (() => void) | null = null
let csrfRejectedHandler: (() => void) | null = null
let stepUpHandler: StepUpHandler | null = null

// Every login and logout sets the CSRF token and so starts a new session
// generation. An auth.required answer to a request begun in an earlier
// generation must not end the current session.
export function setCsrfToken(token: string | null): void {
  csrfToken = token
  generation++
}

export function sessionGeneration(): number {
  return generation
}

export function setUnauthorizedHandler(handler: (() => void) | null): void {
  unauthorizedHandler = handler
}

export function setCsrfRejectedHandler(handler: (() => void) | null): void {
  csrfRejectedHandler = handler
}

// A StepUpHandler asks for the step-up that a request to path needs. It answers
// true once the session is elevated, false when the user cancelled.
export type StepUpHandler = (path: string) => Promise<boolean>

// setStepUpHandler sets what a request refused auth.step_up_required asks
// for a step-up.
export function setStepUpHandler(handler: StepUpHandler | null): void {
  stepUpHandler = handler
}

// withStepUp runs attempt and, when it is refused auth.step_up_required,
// asks for a step-up and runs it once more after a successful one. It asks the
// handler of the time it was sent, as the page may have been left since.
export async function withStepUp<T>(path: string, attempt: () => Promise<T>): Promise<T> {
  const ask = stepUpHandler
  try {
    return await attempt()
  } catch (err) {
    if (!(err instanceof ApiError) || err.code !== "auth.step_up_required" || ask === null) throw err
    if (!(await ask(path))) throw err
    return attempt()
  }
}

export function request<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  return withStepUp(path, () => send<T>(method, path, body, signal))
}

async function send<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const startedIn = generation
  const headers: Record<string, string> = { Accept: "application/json", "Content-Type": "application/json", ...presenceHeader() }
  if (UNSAFE_METHODS.has(method) && csrfToken !== null) headers[CSRF_HEADER] = csrfToken
  let res: Response
  try {
    res = await fetch(path, {
      method,
      headers,
      credentials: "same-origin",
      body: body === undefined ? undefined : JSON.stringify(body),
      signal,
    })
  } catch {
    throw new ApiError(0, "network", UNREACHABLE)
  }
  if (!res.ok) throw await refusal(res, startedIn)
  if (res.status === 204) return undefined as T
  return (await res.json()) as T
}

async function refusal(res: Response, startedIn: number): Promise<ApiError> {
  const err = await problemFrom(res)
  if (err.code === "auth.required" && startedIn === generation) unauthorizedHandler?.()
  if (err.code === "auth.csrf") csrfRejectedHandler?.()
  return err
}

// rawRequest sends a request whose body or answer is not JSON (the file
// manager's text, downloads and uploads), refused like request and asking a
// step-up once on auth.step_up_required, for codeFor when it only comes before
// another request. A body goes as application/octet-stream; fetch sets its
// Content-Length.
export function rawRequest(method: string, path: string, init: { body?: Blob; signal?: AbortSignal; codeFor?: string } = {}): Promise<Response> {
  return withStepUp(init.codeFor ?? path, async () => {
    const startedIn = generation
    const headers: Record<string, string> = presenceHeader()
    if (init.body !== undefined) headers["Content-Type"] = "application/octet-stream"
    if (UNSAFE_METHODS.has(method) && csrfToken !== null) headers[CSRF_HEADER] = csrfToken
    let res: Response
    try {
      res = await fetch(path, { method, headers, credentials: "same-origin", body: init.body, signal: init.signal })
    } catch (err) {
      if (init.signal?.aborted === true) throw err
      throw new ApiError(0, "network", UNREACHABLE)
    }
    if (!res.ok) throw await refusal(res, startedIn)
    return res
  })
}

// upload POSTs body to path, reporting the bytes sent, which fetch cannot;
// an abort of signal rejects with an AbortError.
export function upload<T>(path: string, body: Blob, onProgress: (sent: number) => void, signal: AbortSignal): Promise<T> {
  return withStepUp(
    path,
    () =>
      new Promise<T>((resolve, reject) => {
        const startedIn = generation
        const xhr = new XMLHttpRequest()
        xhr.open("POST", path)
        xhr.setRequestHeader("Content-Type", "application/octet-stream")
        if (csrfToken !== null) xhr.setRequestHeader(CSRF_HEADER, csrfToken)
        xhr.upload.onprogress = (e) => onProgress(e.loaded)
        xhr.onload = () => {
          if (xhr.status >= 200 && xhr.status < 300) {
            try {
              resolve(JSON.parse(xhr.responseText) as T)
            } catch {
              reject(new ApiError(xhr.status, "internal", "The answer to the upload was not understood"))
            }
            return
          }
          const headers = new Headers()
          for (const h of ["Content-Type", "Retry-After"]) {
            const v = xhr.getResponseHeader(h)
            if (v !== null) headers.set(h, v)
          }
          void refusal(new Response(xhr.responseText, { status: xhr.status, headers }), startedIn).then(reject)
        }
        xhr.onerror = () => reject(new ApiError(0, "network", UNREACHABLE))
        xhr.onabort = () => reject(new DOMException("The upload was cancelled", "AbortError"))
        if (signal.aborted) return reject(new DOMException("The upload was cancelled", "AbortError"))
        signal.addEventListener("abort", () => xhr.abort(), { once: true })
        xhr.send(body)
      }),
  )
}

async function problemFrom(res: Response): Promise<ApiError> {
  let problem: Partial<Problem> = {}
  if ((res.headers.get("Content-Type") ?? "").includes("json")) {
    try {
      problem = (await res.json()) as Partial<Problem>
    } catch {
      problem = {}
    }
  }
  const retryAfter = Number.parseInt(res.headers.get("Retry-After") ?? "", 10)
  return new ApiError(
    res.status,
    problem.code ?? "internal",
    problem.detail || res.statusText || "The request failed.",
    problem.errors ?? [],
    Number.isNaN(retryAfter) ? null : retryAfter,
  )
}

function actionPath(name: string, version: number, op: "plan" | "apply" | "read", hostId?: string): string {
  const tail = `/actions/${encodeURIComponent(name)}/v${version}/${op}`
  return hostId === undefined ? `/api/v1${tail}` : `/api/v1/hosts/${encodeURIComponent(hostId)}${tail}`
}

export async function readAction<O>(name: string, version: number, input: object = {}, hostId?: string, signal?: AbortSignal): Promise<O> {
  const res = await request<{ output: O }>("POST", actionPath(name, version, "read", hostId), { input }, signal)
  return res.output
}

export function planAction(name: string, version: number, input: object, hostId?: string, signal?: AbortSignal): Promise<Plan> {
  return request<Plan>("POST", actionPath(name, version, "plan", hostId), { input }, signal)
}

// ApplyOptions are the optional fields of an apply request.
export interface ApplyOptions {
  // The revert timeout of a revertible action, 10 to 900 s; the server
  // defaults to 60 s.
  confirmTimeoutSeconds?: number
}

// applyPlan applies a plan. Composites, long-running and task actions answer
// 202 with the change still applying; the change events say when it ends.
export function applyPlan<O>(plan: Plan, confirmation?: string, options: ApplyOptions = {}): Promise<Change<O>> {
  const body: { planId: string; confirmation?: string; confirmTimeoutSeconds?: number } = { planId: plan.planId }
  if (confirmation !== undefined) body.confirmation = confirmation
  if (options.confirmTimeoutSeconds !== undefined) body.confirmTimeoutSeconds = options.confirmTimeoutSeconds
  return request<Change<O>>("POST", actionPath(plan.action, plan.version, "apply", plan.hostId ?? undefined), body)
}

export function readResource<O>(hostId: string, module: string, resource: string, signal?: AbortSignal): Promise<O> {
  const path = [hostId, "resources", module, resource].map(encodeURIComponent).join("/")
  return request<O>("GET", `/api/v1/hosts/${path}`, undefined, signal)
}

export function listHosts(): Promise<HostList> {
  return readAction<HostList>("core.host.list", 1)
}

export function listRollouts(): Promise<RolloutList> {
  return readAction<RolloutList>("core.update.rollouts", 1, {})
}

export function listTokens(): Promise<TokenList> {
  return readAction<TokenList>("core.token.list", 1)
}

export function listUsers(): Promise<Directory> {
  return readAction<Directory>("core.user.directory", 1)
}

export function listGroups(): Promise<GroupList> {
  return readAction<GroupList>("core.group.list", 1)
}

export function getSignInSettings(): Promise<SignInSettings> {
  return readAction<SignInSettings>("auth.settings.get", 1)
}

// The enrollment token travels in the request body only: the page reads it
// from the URL fragment, which the browser never sends.
export function beginEnrollment(token: string): Promise<EnrollmentStart> {
  return request<EnrollmentStart>("POST", "/api/v1/enroll/begin", { token })
}

export function finishEnrollment(token: string, password: string, code: string): Promise<Session> {
  return request<Session>("POST", "/api/v1/enroll/finish", { token, password, code })
}

// The browser goes to OIDC_START_PATH itself: the controller answers with a
// redirect to the provider.
export const OIDC_START_PATH = "/api/v1/auth/oidc/start"

export function getSignInMethods(): Promise<SignInMethods> {
  return request<SignInMethods>("GET", "/api/v1/auth/methods")
}

export function getTailscaleMatch(): Promise<TailscaleMatch> {
  return request<TailscaleMatch>("GET", "/api/v1/auth/tailscale")
}

// signInTailscale answers a session, or the code step while it waits.
export function signInTailscale(): Promise<Session | TailscaleCodeStep> {
  return request<Session | TailscaleCodeStep>("POST", "/api/v1/auth/tailscale", {})
}

// stepUp elevates the session for 15 minutes with a fresh authenticator code.
export function stepUp(code: string): Promise<void> {
  return request<void>("POST", "/api/v1/auth/step-up", { code })
}

export function finishCodeStep(code: string): Promise<Session> {
  return request<Session>("POST", "/api/v1/auth/totp", { code })
}

export function getListenerState(): Promise<ListenerState> {
  return request<ListenerState>("GET", "/api/v1/controller/listeners")
}

function changePath(id: string, tail = ""): string {
  return `/api/v1/changes/${encodeURIComponent(id)}${tail}`
}

export function getChange(id: string): Promise<Change> {
  return request<Change>("GET", changePath(id))
}

export function confirmChange(id: string): Promise<Change> {
  return request<Change>("POST", changePath(id, "/confirm"))
}

export function revertChange(id: string): Promise<Change> {
  return request<Change>("POST", changePath(id, "/revert"))
}

export function undoChange(id: string): Promise<Change> {
  return request<Change>("POST", changePath(id, "/undo"))
}

// repairChange answers the change a repair started, or a plan that the
// caller applies with applyPlan.
export function repairChange(id: string, body: RepairBody = {}): Promise<RepairResult> {
  return request<RepairResult>("POST", changePath(id, "/repair"), body)
}

export function releaseChange(id: string, reason: string): Promise<ReleaseResult> {
  return request<ReleaseResult>("POST", changePath(id, "/release"), { reason })
}

export async function listEffects(id: string): Promise<Effect[]> {
  const res = await request<{ effects: Effect[] }>("GET", changePath(id, "/effects"))
  return res.effects
}

// observeEffect is the read-only preview of a resolution.
export function observeEffect(id: string, seq: number): Promise<ObserveResult> {
  return request<ObserveResult>("GET", changePath(id, `/effects/${seq}/observe`))
}

export function resolveEffect(id: string, seq: number, body: { resolution: Resolution; resource?: string }): Promise<Effect> {
  return request<Effect>("POST", changePath(id, `/effects/${seq}/resolve`), body)
}

export async function listSteps(id: string): Promise<Step[]> {
  const res = await request<{ steps: Step[] }>("GET", changePath(id, "/steps"))
  return res.steps
}

export function getAvailability(hostId: string, module: string): Promise<ModuleAvailability> {
  return request<ModuleAvailability>("GET", `/api/v1/hosts/${encodeURIComponent(hostId)}/modules/${encodeURIComponent(module)}/availability`)
}

// Details that say only that some field is wrong; the fields say which and why.
const VAGUE = new Set(["invalid input", "input does not match the action's schema"])

// fieldName is a JSON pointer in words: "/controllerAddress" is "Controller address"
// and "/ports/0/host" is "Ports 1 host". A part that is no name of ours, such as a
// variable's, stays as it is.
function fieldName(path: string): string {
  const parts = path.split("/").slice(1).map((part) => {
    if (/^\d+$/.test(part)) return String(Number(part) + 1)
    if (/^[a-z]+([A-Z][a-z]+)*$/.test(part)) return part.replace(/[A-Z]/g, (c) => ` ${c.toLowerCase()}`)
    return part.replace(/~1/g, "/").replace(/~0/g, "~")
  })
  const name = parts.join(" ")
  return /^[a-z]+( |$)/.test(name) ? name.charAt(0).toUpperCase() + name.slice(1) : name
}

// fieldReasons says which fields were refused and why.
export function fieldReasons(fields: readonly FieldError[]): string {
  return fields.map((f) => (fieldName(f.path) === "" ? f.message : `${fieldName(f.path)}: ${f.message}`)).join("; ")
}

// names reports whether detail begins with the refused field, as a refusal does
// that explains it: "controllerAddress x:1 is not host:port ...".
function names(detail: string, field: FieldError): boolean {
  const last = field.path.slice(field.path.lastIndexOf("/") + 1)
  return last !== "" && (detail.startsWith(`${last} `) || detail.startsWith(`${last}:`))
}

// errorMessage is what a page says of err, with the refused fields that the
// error's own detail leaves out.
export function errorMessage(err: unknown): string {
  if (!(err instanceof ApiError)) return "Something went wrong. Try again."
  // This detail names the host by its id, and the page shows which one it is.
  // Others give its name, where two hosts take part.
  if (err.code === "host.offline" && /^host \S+ is offline$/.test(err.message)) return "The host is offline."
  // The page shows what was asked and of which host; an action's name and a host's id say nothing there.
  const reason = /^action [\w.-]+ is unavailable on host \S+: (.+)$/s.exec(err.message)?.[1]
  if (err.code === "module.unavailable" && reason !== undefined) return reason
  const untold = err.fields.filter((f) => f.message !== "" && !err.message.includes(f.message) && !names(err.message, f))
  if (untold.length === 0) return err.message
  return VAGUE.has(err.message) ? fieldReasons(untold) : `${err.message}. ${fieldReasons(untold)}`
}

// changeInProgress reports whether a change has not ended yet.
export function changeInProgress(change: Pick<Change, "state">): boolean {
  return IN_PROGRESS_STATES.has(change.state)
}

// changeError is the failure a change ended with, or null while it
// succeeded, was resolved or is still in progress. A reverted change failed
// only when it carries an error, as after a failed verify; one an operator
// or the confirmation timer reverted carries none.
export function changeError(change: Change): string | null {
  if (SUCCESSFUL_STATES.has(change.state) || IN_PROGRESS_STATES.has(change.state) || RESOLVED_STATES.has(change.state)) return null
  if (change.state === "reverted") return change.error?.message ?? null
  return change.error?.message ?? `The change ended in state ${change.state}.`
}
