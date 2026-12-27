import type { ReactElement } from "react"
import { render, screen, waitFor, within, type RenderResult } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { QueryClient } from "@tanstack/react-query"
import { MemoryRouter } from "react-router"
import { expect, vi } from "vitest"
import type { Change, Host, Plan, Scope, Session } from "@/api/types"
import { Providers } from "@/providers"
import { HostScope } from "@/session/can"
import { SessionContext } from "@/session/session-context"
import { LocationProbe } from "./location-probe"

export interface FetchCall {
  method: string
  path: string
  headers: Headers
  body: unknown
  // raw is a body that is not a JSON string, such as a file's bytes.
  raw?: BodyInit | null
}

export interface StubResponse {
  status?: number
  body?: unknown
  headers?: Record<string, string>
}

export type StubHandler = StubResponse | ((call: FetchCall) => StubResponse | Promise<StubResponse>)

// A string body with a Content-Type that is not JSON goes as it is.
function toResponse({ status = 200, body, headers = {} }: StubResponse): Response {
  const h = new Headers(headers)
  if (typeof body === "string" && h.has("Content-Type") && !(h.get("Content-Type") ?? "").includes("json")) {
    return new Response(body, { status, headers: h })
  }
  if (body !== undefined && !h.has("Content-Type")) {
    h.set("Content-Type", status >= 400 ? "application/problem+json" : "application/json")
  }
  return new Response(body === undefined ? null : JSON.stringify(body), { status, headers: h })
}

export function stubFetch(routes: Record<string, StubHandler>): FetchCall[] {
  const calls: FetchCall[] = []
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const href = typeof input === "string" ? input : input instanceof URL ? input.href : input.url
      const url = new URL(href, "http://localhost")
      const method = (init?.method ?? "GET").toUpperCase()
      const call: FetchCall = {
        method,
        path: url.pathname + url.search,
        headers: new Headers(init?.headers),
        body: typeof init?.body === "string" ? (JSON.parse(init.body) as unknown) : undefined,
        raw: typeof init?.body === "string" ? undefined : init?.body,
      }
      calls.push(call)
      const handler = routes[`${method} ${url.pathname}`]
      if (handler === undefined) {
        return toResponse({
          status: 404,
          body: { type: "about:blank", title: "Not found", status: 404, detail: `no stub for ${method} ${url.pathname}`, code: "not_found" },
        })
      }
      return toResponse(typeof handler === "function" ? await handler(call) : handler)
    }),
  )
  return calls
}

// noHostYet is what the controller answers a member without a host.
export const noHostYet: StubResponse = {
  status: 403,
  body: { type: "about:blank", title: "Forbidden", status: 403, detail: "you have access to no host yet; an admin can give it", code: "auth.forbidden" },
}

export const adminSession: Session = {
  user: { id: "u-admin", username: "admin", role: "admin", allHosts: "admin", state: "active", createdAt: "2026-10-19T08:00:00Z" },
  csrfToken: "csrf-1",
  expiresAt: "2026-10-19T20:00:00Z",
  token: null,
}

export function memberSession(allHosts: Scope | "" = ""): Session {
  return { ...adminSession, user: { ...adminSession.user, id: "u-member", username: "mia", role: "member", allHosts } }
}

// session is what a page rendered without a SessionProvider sees, and
// hostScope what a module component rendered alone sees; the host and
// change pages provide their own host scope.
export function renderWithProviders(
  ui: ReactElement,
  { path = "/", session = adminSession, hostScope = "admin" }: { path?: string | { pathname: string; state: unknown }; session?: Session | null; hostScope?: Scope | "" } = {},
): RenderResult & { client: QueryClient } {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const sessionValue = { status: "ready" as const, session, loggedOut: false, ended: false, setSession: () => undefined, logout: async () => undefined }
  const result = render(
    <MemoryRouter initialEntries={[path]}>
      <Providers client={client}>
        <SessionContext value={sessionValue}>
          <HostScope value={hostScope}>
            {ui}
            <LocationProbe />
          </HostScope>
        </SessionContext>
      </Providers>
    </MemoryRouter>,
  )
  return { ...result, client }
}

export function makeHost(over: Partial<Host> = {}): Host {
  return {
    id: "h1",
    name: "web-1",
    scope: "admin", isLocal: false,
    state: "enrolled",
    online: true,
    lastSeenAt: "2026-11-11T08:00:00Z",
    agentVersion: "1.0.0",
    protocolVersion: 1,
    os: "debian-12",
    arch: "amd64",
    supported: true,
    modules: [],
    ingestion: null,
    ...over,
  }
}

export function makePlan(action: string, over: Partial<Plan> = {}): Plan {
  return {
    planId: "p1",
    hostId: null,
    action,
    version: 1,
    inputHash: "h",
    diff: [{ op: "+", text: action }],
    guards: [],
    expiresAt: "2026-11-11T09:00:00Z",
    confirmation: null,
    ...over,
  }
}

export function makeChange(action: string, output: unknown, over: Partial<Change> = {}): Change {
  return {
    id: "c1",
    hostId: null,
    action,
    version: 1,
    class: "irreversible",
    state: "completed",
    actor: "user:u1",
    createdAt: "2026-11-11T08:00:00Z",
    updatedAt: "2026-11-11T08:00:00Z",
    revertDeadline: null,
    output,
    error: null,
    compensatedBy: null,
    parentChangeId: null,
    owner: null,
    repairedBy: null,
    repairOutcome: null,
    override: null,
    ...over,
  }
}

/** Presses the page beside the topmost dialog. */
export async function pressBesideDialog(): Promise<void> {
  const backdrops = [...document.querySelectorAll<HTMLElement>(".dr-overlay-backdrop")]
  await userEvent.setup({ pointerEventsCheck: 0 }).click(backdrops[backdrops.length - 1]!)
}

// expectMissing sends form, a FormDialog, too early and expects it to say what is missing.
export async function expectMissing(user: ReturnType<typeof userEvent.setup>, form: HTMLElement, missing: string) {
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  expect(within(form).getAllByRole("alert").map((a) => a.textContent)).toContain(missing)
}

// discardForm leaves a filled FormDialog by Escape and answers its question.
export async function discardForm(user: ReturnType<typeof userEvent.setup>) {
  await user.keyboard("{Escape}")
  await user.click(await screen.findByRole("button", { name: "Discard changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
}

// choose picks option in the kit's Select called label.
export async function choose(user: ReturnType<typeof userEvent.setup>, label: string, option: string) {
  await user.click(screen.getByRole("combobox", { name: label }))
  await user.click(await screen.findByRole("option", { name: option }))
}
