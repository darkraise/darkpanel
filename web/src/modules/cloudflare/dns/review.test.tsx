import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { afterEach, expect, test } from "vitest"
import { changeQueryKey } from "@/api/client"
import type { Change } from "@/api/types"
import { actionPath, dnsHosts, inputsOf, refusedWith, stubDns } from "@/test/dns-stubs"
import { discardForm, makeChange, renderWithProviders, type StubHandler, type StubResponse } from "@/test/utils"
import { npProxyHost } from "@/modules/npm/fixtures"
import * as fx from "./fixtures"
import { ZonePage } from "./zone-page"

const ID = fx.domains.default.details.zone.id
const CREATE = "cloudflare.record.create"
const DELETE = "cloudflare.record.delete"

function show(own: Record<string, StubHandler> = {}) {
  const calls = stubDns("default", own)
  // As in the app, where a failed read is repeated unless a page says otherwise.
  const client = new QueryClient({ defaultOptions: { queries: { retry: 2, retryDelay: 1 } } })
  const page = renderWithProviders(
    <QueryClientProvider client={client}>
      <h1>Cloudflare</h1>
      <ZonePage id={ID} />
      <Toaster />
    </QueryClientProvider>,
  )
  return { ...page, client, calls, user: userEvent.setup() }
}

afterEach(() => act(() => void toast.dismiss()))

type User = ReturnType<typeof userEvent.setup>
const press = async (user: User, name: string) => user.click(await screen.findByRole("button", { name }))
async function pick(user: User, item: string, record = "A record blog.example.com") {
  await press(user, `Actions for the ${record}`)
  await user.click(await screen.findByRole("menuitem", { name: item }))
}
async function add(user: User) {
  await press(user, "Add record")
  await user.type(await screen.findByLabelText("Name"), "vpn")
  await user.type(screen.getByLabelText("IPv4 address"), "203.0.113.7")
  await press(user, "Review change")
}
const canApply = () => waitFor(() => expect(screen.getByRole<HTMLButtonElement>("button", { name: /^(Apply|Delete)$/ }).disabled).toBe(false))

// failedToast is what a toast says of the deletion that failed.
const failedToast = () =>
  waitFor(() => {
    const toasts = [...document.querySelectorAll<HTMLElement>(".dr-toast-body")].filter((t) => t.querySelector(".dr-toast-title")!.textContent === "Failed: Delete A record mail.example.com")
    expect(toasts).toHaveLength(1)
    return toasts[0]!.querySelector<HTMLElement>(".dr-toast-description")!
  })

const SAID: Record<string, string> = {
  "cloud.auth_failed": "Cloudflare rejected the stored token. Connect the account again.",
  "cloud.permission_missing": "The stored token may not do this. It needs Zone Read and DNS: Edit for this domain.",
  "cloud.rate_limited": "Cloudflare was asked too often. Try again in 5 minutes.",
  "cloud.unavailable": "Cloudflare did not answer. Try again.",
  "cloud.uncertain_outcome": "Cloudflare did not say whether it stored the change. Open the change to check.",
}

test.each(Object.entries(SAID))("%s is said in one sentence by the page, a form, a review and a toast", async (code, said) => {
  const refused = refusedWith(502, code, "Provider unavailable")
  const running = (id: string) => makeChange(DELETE, null, { id, state: "applying" })
  const ended = new Set<string>()
  const read = (id: string): StubHandler => () => ({ body: ended.has(id) ? { ...running(id), state: "needs_repair", error: { ...fx.ended.lost.error, cause: code } } : running(id) })
  const ids = ["c-1", "c-2"]
  // What Cloudflare answers so now.
  let at = "read"
  const unless = (step: string, answer: () => StubResponse): StubHandler => () => (at === step ? refused : answer())
  const { user, calls, client } = show({
    [actionPath("cloudflare.record.list", "read")]: unless("read", () => ({ body: { output: fx.domains.default.list } })),
    [actionPath(CREATE, "plan")]: refused,
    [actionPath(DELETE, "plan")]: unless("plan", () => ({ body: fx.plans.delete })),
    [actionPath(DELETE, "apply")]: unless("apply", () => ({ status: 202, body: running(ids[ended.size]!) })),
    "GET /api/v1/changes/c-1": read("c-1"),
    "GET /api/v1/changes/c-2": read("c-2"),
  })
  const alert = async () => (await screen.findByRole("alert")).textContent
  const leave = async () => {
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  }
  const remove = async () => {
    await pick(user, "Delete", "A record mail.example.com")
    await canApply()
    await press(user, "Delete")
  }
  const end = async (id: string) => {
    ended.add(id)
    await act(() => client.invalidateQueries({ queryKey: changeQueryKey(id) }))
  }

  expect(await alert()).toBe(`Couldn't load the records: ${said}Retry`)
  // Longer than the client would wait before it asks again.
  await new Promise((resolve) => setTimeout(resolve, 50))
  expect(inputsOf(calls, "cloudflare.record.list", "read")).toEqual([{ zone: ID }])

  at = "plan"
  await press(user, "Retry")
  await add(user)
  expect(await alert()).toBe(said)
  await discardForm(user)
  await pick(user, "Delete", "A record mail.example.com")
  expect(await alert()).toBe(said)
  await leave()

  at = "apply"
  await remove()
  expect(await alert()).toBe(said)
  await leave()

  at = ""
  await remove()
  await screen.findByText("Applying")
  await end("c-1")
  expect(await alert()).toBe(said)
  await leave()
  await remove()
  await screen.findByText("Applying")
  await leave()
  await end("c-2")
  expect((await failedToast()).textContent).toBe(said)
}, 20_000)

test("a toast leads to the page that a refusal ends with", async () => {
  const running = makeChange(DELETE, null, { id: "c-1", state: "applying" })
  let change: Change = running
  const { user, client } = show({ [actionPath(DELETE, "apply")]: { status: 202, body: running }, "GET /api/v1/changes/c-1": () => ({ body: change }) })
  await pick(user, "Delete", "A record mail.example.com")
  await canApply()
  await press(user, "Delete")
  await screen.findByText("Applying")
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  change = { ...running, state: "failed", error: { code: "plan.state_changed", message: `the domain changed since the plan: ${fx.refused.inUse.message}` } }
  await act(() => client.invalidateQueries({ queryKey: changeQueryKey("c-1") }))
  expect(within(await failedToast()).getByRole("link", { name: "Panel exposure" }).getAttribute("href")).toBe("/hosts/01JE00000000000000000000H1/panel")
})

test("a change whose answer was lost says so, and leads to its page", async () => {
  const { state, error } = fx.ended.lost
  const { user } = show({ [actionPath(CREATE, "apply")]: { body: makeChange(CREATE, null, { id: "c-lost", state, error }) } })
  await add(user)
  await canApply()
  await press(user, "Apply")
  expect((await screen.findByRole("alert")).textContent).toBe("Cloudflare did not say whether it stored the change. Open the change to check.")
  expect(screen.getByText("Needs repair")).toBeTruthy()
  expect(screen.getByRole("link", { name: "View change" }).getAttribute("href")).toBe("/changes/c-lost")
})

test("the hosts that serve the name are named beside the plan, which does not wait for them", async () => {
  const proxyHosts = (id: string) => actionPath("npm.proxyhost.list", "read", id)
  const { user, calls } = show({
    [actionPath("core.host.list", "read")]: { body: { output: { hosts: [...dnsHosts, { ...dnsHosts[0], id: "h-off", name: "off-1" }, { ...dnsHosts[0], id: "h-slow", name: "slow-1" }] } } },
    [proxyHosts("h-db-1")]: refusedWith(502, "npm.unhealthy", "the Nginx Proxy Manager API is not available"),
    [proxyHosts("h-web-1")]: refusedWith(404, "not_found", "no Nginx Proxy Manager instance is deployed on this host"),
    [proxyHosts("h-off")]: { body: { output: { items: [npProxyHost({ domains: ["blog.example.com"], enabled: false })] } } },
    [proxyHosts("h-slow")]: () => new Promise(() => undefined),
  })
  const lines = ["Nginx Proxy Manager on vps-1 serves this name.", "db-1 could not be asked whether it serves this name."]
  const said = () => waitFor(() => expect([...screen.getByRole("alert").querySelectorAll("li")].map((l) => l.textContent)).toEqual(lines))
  await pick(user, "Edit")
  await user.type(await screen.findByLabelText("Comment"), "!")
  expect(calls.filter((c) => c.path.includes("npm."))).toEqual([])
  await press(user, "Review change")
  await said()
  await user.keyboard("{Escape}")
  await press(user, "Cancel")
  await press(user, "Discard changes")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())

  await pick(user, "Delete")
  await said()
  await canApply()
  // An offline host is not asked.
  expect(calls.some((c) => c.path.includes("/hosts/h-web-3/"))).toBe(false)
  await press(user, "Delete")
  expect(await screen.findByText("Completed")).toBeTruthy()
})
