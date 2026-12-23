import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { describe, expect, test } from "vitest"
import { actionPath, dnsHosts, inputsOf, refusedWith, stubDns } from "@/test/dns-stubs"
import { makeChange, renderWithProviders, type StubHandler } from "@/test/utils"
import { npProxyHost } from "@/modules/npm/fixtures"
import * as fx from "./fixtures"
import { ZonePage } from "./zone-page"

const ID = fx.domains.default.details.zone.id
const CREATE = "cloudflare.record.create"
const UPDATE = "cloudflare.record.update"
const DELETE = "cloudflare.record.delete"

function show(own: Record<string, StubHandler> = {}) {
  const calls = stubDns("default", own)
  // As in the app, where a failed read is repeated unless a page says otherwise.
  const client = new QueryClient({ defaultOptions: { queries: { retry: 2, retryDelay: 1 } } })
  const page = renderWithProviders(
    <QueryClientProvider client={client}>
      <h1>Cloudflare</h1>
      <ZonePage id={ID} />
    </QueryClientProvider>,
  )
  return { ...page, calls, user: userEvent.setup() }
}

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
const canApply = () => waitFor(() => expect(screen.getByRole<HTMLButtonElement>("button", { name: "Apply" }).disabled).toBe(false))

describe("what Cloudflare answered is said in words that help", () => {
  const provider = (code: string) => refusedWith(502, code, "Provider unavailable")

  test("by a page, whose read is not repeated by itself", async () => {
    const { calls } = show({ [actionPath("cloudflare.record.list", "read")]: provider("cloud.auth_failed") })
    expect((await screen.findByRole("alert")).textContent).toBe("Couldn't load the records: Cloudflare rejected the stored token. Connect the account again.Retry")
    // Longer than the client would wait before it asks again.
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(inputsOf(calls, "cloudflare.record.list", "read")).toEqual([{ zone: ID }])
  })

  test("by a form", async () => {
    const { user } = show({ [actionPath(CREATE, "plan")]: provider("cloud.permission_missing") })
    await add(user)
    expect((await screen.findByRole("alert")).textContent).toBe("The stored token may not do this. It needs Zone Read and DNS: Edit for this domain.")
  })

  test("by a review, before and after Apply", async () => {
    const { user } = show({ [actionPath(DELETE, "plan")]: provider("cloud.rate_limited"), [actionPath(UPDATE, "apply")]: provider("cloud.unavailable") })
    await pick(user, "Delete", "A record mail.example.com")
    expect((await screen.findByRole("alert")).textContent).toBe("Cloudflare was asked too often. Try again in 5 minutes.")
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    await pick(user, "Edit", "TXT record _dmarc.example.com")
    await user.type(await screen.findByLabelText("Comment"), "why")
    await press(user, "Review change")
    await canApply()
    await press(user, "Apply")
    expect((await screen.findByRole("alert")).textContent).toBe("Cloudflare did not answer. Try again.")
  })
})

test("a change whose answer was lost says so, and leads to its page", async () => {
  const { state, error } = fx.ended.lost
  const { user } = show({ [actionPath(CREATE, "apply")]: { body: makeChange(CREATE, null, { id: "c-lost", state, error }) } })
  await add(user)
  await canApply()
  await press(user, "Apply")
  expect((await screen.findByRole("alert")).textContent).toBe("Cloudflare did not say whether it stored the change. Open the change to check.")
  expect(screen.getByText("needs_repair")).toBeTruthy()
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
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())

  await pick(user, "Delete")
  await said()
  await canApply()
  // An offline host is not asked.
  expect(calls.some((c) => c.path.includes("/hosts/h-web-3/"))).toBe(false)
  await press(user, "Apply")
  expect(await screen.findByText("completed")).toBeTruthy()
})
