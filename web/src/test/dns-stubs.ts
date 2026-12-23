import type { Host } from "@/api/types"
import * as fx from "@/modules/cloudflare/dns/fixtures"
import { dnsMock, type DnsState } from "../../e2e/dns-fixtures"
import { makeHost, stubFetch, type FetchCall, type StubHandler, type StubResponse } from "./utils"

const moduleOn = (id: string) => ({ id, version: 1, enabled: true, available: true, reason: null, checkedAt: null })

export const dnsHosts: Host[] = fx.hosts.map((h) => makeHost({ ...h, modules: ["hostinfo", "npm"].map(moduleOn) }))

export const refusedWith = (status: number, code: string, detail: string, errors: fx.Refusal["fields"] = []): StubResponse => ({
  status,
  body: { type: "about:blank", title: "Refused", status, detail, code, errors },
})

export const actionPath = (action: string, op: "read" | "plan" | "apply", host?: string) => `POST /api/v1${host === undefined ? "" : `/hosts/${host}`}/actions/${action}/v1/${op}`

// stubDns answers the DNS pages as the mock API of the browser tests does, but for the
// routes of own.
export function stubDns(state: DnsState = "default", own: Record<string, StubHandler> = {}): FetchCall[] {
  const answer = dnsMock(state)
  const given: Record<string, StubHandler> = { [actionPath("core.host.list", "read")]: { body: { output: { hosts: dnsHosts } } }, ...own }
  const mocked: StubHandler = ({ path, body }) => {
    const reply = answer(path, (body ?? {}) as Parameters<typeof answer>[1])
    return reply === null ? refusedWith(404, "not_found", `no answer for ${path}`) : { status: reply.status, body: reply.json }
  }
  return stubFetch(new Proxy(given, { get: (routes, route: string) => routes[route] ?? mocked }))
}

export const inputsOf = (calls: FetchCall[], action: string, op: "read" | "plan" = "plan") =>
  calls.filter((c) => `${c.method} ${c.path}` === actionPath(action, op)).map((c) => (c.body as { input: Record<string, unknown> }).input)
