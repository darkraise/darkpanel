import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, test, vi } from "vitest"
import { connectEvents } from "@/api/events"
import { App } from "@/app"
import { formatTime } from "@/lib/format"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import { actionPath, inputsOf, refusedWith, stubDns } from "@/test/dns-stubs"
import { EvtSource } from "@/test/evt-source"
import { makeChange, memberSession, renderWithProviders, type StubHandler } from "@/test/utils"
import * as fx from "./fixtures"
import type { DnsState } from "../../../../e2e/dns-fixtures"
import { ZonePage } from "./zone-page"

afterEach(() => vi.restoreAllMocks())

const ID = fx.domains.default.details.zone.id

async function show(state: DnsState = "default", own: Record<string, StubHandler> = {}) {
  const calls = stubDns(state, own)
  const page = renderWithProviders(
    <>
      <h1>Cloudflare</h1>
      <ZonePage id={ID} />
    </>,
  )
  await screen.findByRole("table", { name: "DNS records" })
  return { ...page, calls, user: userEvent.setup() }
}

type User = ReturnType<typeof userEvent.setup>
const names = () => [...screen.getByRole<HTMLTableElement>("table", { name: "DNS records", hidden: true }).rows].slice(1).map((r) => r.querySelector("td span")!.textContent)
const count = () => screen.getByText(/^Showing /).textContent
const find = () => screen.getByLabelText<HTMLInputElement>("Find records")
const press = (user: User, name: string | RegExp) => user.click(screen.getByRole("button", { name }))
async function menu(user: User, record: string) {
  await press(user, `Actions for the ${record}`)
  return (await screen.findAllByRole("menuitem")).map((i) => i.textContent)
}
const canApply = () => waitFor(() => expect(screen.getByRole<HTMLButtonElement>("button", { name: /^(Apply|Delete)$/ }).disabled).toBe(false))
async function remove(user: User, record: string) {
  await menu(user, record)
  await user.click(screen.getByRole("menuitem", { name: "Delete" }))
  await canApply()
}
// apply sends the open form, applies its plan and closes the review.
async function apply(user: User) {
  await press(user, "Review change")
  await canApply()
  await press(user, /^(Apply|Delete)$/)
  await screen.findByText("Completed")
  await user.click(screen.getAllByRole("button", { name: "Close" })[0]!)
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
}

describe("a domain with a notice", () => {
  test.each<[state: DnsState, first: string]>([
    ["pending", "This domain does not use Cloudflare name servers yet; its records are shown only."],
    ["initializing", "Cloudflare has not set this domain up yet; its records are shown only."],
    ["moved", "Your registrar no longer points this domain to Cloudflare."],
    ["inactive", "This domain is not active at Cloudflare; its records are shown only."],
    ["partial", "Another provider answers for this domain."],
    ["secondary", "This domain is copied from another server."],
    ["internal", "This domain answers in private networks only; its records are shown only."],
    ["names", "Darkpanel cannot read which names it uses itself, so it changes no record now."],
    ["large", "This domain has 12,400 records."],
  ])("%s changes no record", async (state, first) => {
    const { user } = await show(state)
    expect(screen.getByRole("note").querySelector("p")!.textContent).toBe(first)
    expect(screen.queryByRole("button", { name: "Add record" })).toBeNull()
    expect(await menu(user, state === "large" ? "A record tenant-0001.example.com" : "A record mail.example.com")).toEqual(["Details"])
  })

  test("paused changes them all the same", async () => {
    const { user } = await show("paused")
    expect(screen.getByRole("note").textContent).toBe("Paused at Cloudflare: all records answer as DNS only, so server addresses are public.")
    expect(screen.getByRole("button", { name: "Add record" })).toBeTruthy()
    expect(await menu(user, "A record mail.example.com")).toEqual(["Details", "Edit", "Delete"])
  })
})

test("records are found by name, value and comment, and the count says how many there are", async () => {
  const { user } = await show()
  expect(count()).toBe("Showing 35 of 35 records")
  for (const [text, found] of [["relay", ["lists.example.com", "relay.example.com"]], ["203.0.113.25", ["mail.example.com"]], ["search cons", ["example.com"]], ["bücher", ["xn--bcher-kva.example.com"]]] as const) {
    await user.clear(find())
    await user.type(find(), text)
    expect(names(), text).toEqual(found)
    expect(count()).toBe(`Showing ${found.length} of 35 records`)
  }
})

test("a record that is added, or gets another name, is shown whatever was searched for", async () => {
  const { user } = await show("many")
  expect(count()).toBe("Showing 100 of 171 records")
  await user.type(find(), "tenant-0001")
  await press(user, "Add record")
  await user.type(screen.getByLabelText("Name"), "zebra")
  await user.type(screen.getByLabelText("IPv4 address"), "203.0.113.7")
  await apply(user)
  await waitFor(() => expect(names().pop()).toBe("zebra.example.com"))
  expect([find().value, count()]).toEqual(["", "Showing 172 of 172 records"])
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Add record" })))

  await user.type(find(), "tenant-0001")
  await menu(user, "A record tenant-0001.example.com")
  await user.click(screen.getByRole("menuitem", { name: "Edit" }))
  await user.clear(screen.getByLabelText("Name"))
  await user.type(screen.getByLabelText("Name"), "zulu")
  await apply(user)
  await waitFor(() => expect(names().pop()).toBe("zulu.example.com"))
  expect([find().value, count()]).toEqual(["", "Showing 172 of 172 records"])
}, 20_000)

test("a change made here reads the domain again once, although the event stream tells of it as well", async () => {
  let source: EvtSource | undefined
  const { user, calls, client } = await show()
  const close = connectEvents(client, (url) => (source = new EvtSource(url)) as unknown as EventSource)
  await screen.findByRole("button", { name: "Recent changes" })
  await remove(user, "A record mail.example.com")
  const reads = () => ["cloudflare.record.list", "cloudflare.zone.get"].map((action) => inputsOf(calls, action, "read").length)
  const before = reads()
  const more = () => reads().map((n, i) => n - before[i]!)
  await press(user, /^(Apply|Delete)$/)
  await screen.findByText("Completed")
  const [changeId] = screen.getByRole("link", { name: "View change" }).getAttribute("href")!.split("/").slice(-1)
  const tell = (state: string) => act(async () => source!.emit("change", { hostId: "", changeId, action: "cloudflare.record.delete", state, updatedAt: fx.dnsNow }))
  await waitFor(() => expect(names()).not.toContain("mail.example.com"))
  await tell("completed")
  expect(more()).toEqual([1, 1])
  // Its undo, which no dialog of this page follows.
  await tell("undoing")
  await tell("reverted")
  expect(more()).toEqual([2, 2])
  close()
})

test("facts that could not be read again say so, and so does the list of changes", async () => {
  let limited = false
  const { user } = await show("default", {
    [actionPath("cloudflare.zone.get", "read")]: () => (limited ? refusedWith(502, "cloud.rate_limited", "Provider rate limit") : { body: { output: fx.domains.default.details } }),
  })
  await screen.findByRole("button", { name: "Recent changes" })
  expect(screen.queryByRole("alert")).toBeNull()
  limited = true
  await press(user, "Refresh")
  const why = "Cloudflare was asked too often. Try again in 5 minutes."
  expect((await screen.findByRole("alert")).textContent).toBe(`Couldn't load the facts of the domain: ${why}Retry`)
  expect(screen.getByRole("group", { name: "About the domain" }).textContent).toContain("ada.ns.cloudflare.com")
  await press(user, "Recent changes")
  const dialog = await screen.findByRole("dialog", { name: "Recent changes" })
  expect(within(dialog).getByText(`The newest changes of the records of example.com, read ${formatTime(fx.dnsNow)}`)).toBeTruthy()
  expect(within(dialog).getByRole("alert").textContent).toBe(`Couldn't load the newest changes: ${why}Retry`)
  limited = false
  await user.click(within(dialog).getByRole("button", { name: "Retry" }))
  await waitFor(() => expect(screen.queryByRole("alert", { hidden: true })).toBeNull())
})

test("facts that were never read are unknown, and say why", async () => {
  await show("default", { [actionPath("cloudflare.zone.get", "read")]: refusedWith(502, "cloud.unavailable", "Provider unavailable") })
  expect((await screen.findByRole("alert")).textContent).toBe("Couldn't load the facts of the domain: Cloudflare did not answer. Try again.Retry")
  expect(screen.getByRole("group", { name: "About the domain" }).textContent).toContain("Unknown")
  expect(screen.queryByRole("button", { name: "Recent changes" })).toBeNull()
})

test("a deletion says which of two records with one name it is", async () => {
  const { user } = await show()
  await remove(user, "A record cdn.example.com (203.0.113.22)")
  expect(screen.getByRole("dialog", { name: "Delete A record cdn.example.com (203.0.113.22)" })).toBeTruthy()
})

test("the last record of a domain leaves the focus to the button that adds one", async () => {
  let gone = false
  const { list } = fx.domains.default
  const { user } = await show("default", {
    [actionPath("cloudflare.record.list", "read")]: () => ({ body: { output: { ...list, records: gone ? [] : list.records.filter((r) => r.name === "mail.example.com"), total: gone ? 0 : 1 } } }),
    [actionPath("cloudflare.record.delete", "apply")]: () => {
      gone = true
      return { body: makeChange("cloudflare.record.delete", null, { id: "c-1" }) }
    },
  })
  await remove(user, "A record mail.example.com")
  await press(user, /^(Apply|Delete)$/)
  await screen.findByText("No records yet")
  await user.click(screen.getAllByRole("button", { name: "Close" })[0]!)
  await waitFor(() => expect(document.activeElement?.hasAttribute(FALLBACK_FOCUS)).toBe(true))
  expect(document.activeElement!.textContent).toBe("Add record")
})

test("the changes made here lead to their page, and the copy is a file with the domain's text", async () => {
  const { user } = await show()
  await waitFor(() => screen.getByRole("button", { name: "Recent changes" }))
  await press(user, "Recent changes")
  const dialog = await screen.findByRole("dialog", { name: "Recent changes" })
  expect(within(dialog).getAllByRole("link").map((l) => l.getAttribute("href"))).toEqual(fx.domains.default.details.changes.map((c) => `/changes/${c.changeId}`))
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())

  const files: Blob[] = []
  const saves: string[][] = []
  vi.stubGlobal("URL", Object.assign(URL, { createObjectURL: (file: Blob) => `blob:${files.push(file)}`, revokeObjectURL: () => undefined }))
  const saved = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
    saves.push([this.download, this.href])
  })
  await press(user, "Download a copy")
  await waitFor(() => expect(saved).toHaveBeenCalledOnce())
  expect(saves).toEqual([["example.com-2026-12-22.txt", "blob:1"]])
  expect(await files[0]!.text()).toContain("mail.example.com.\t3600\tIN\tA\t203.0.113.25\n")
})

test("a member is told that only admins see the DNS pages", async () => {
  const calls = stubDns("default", { "GET /api/v1/auth/session": { body: memberSession("operate") } })
  renderWithProviders(<App />, { path: `/cloudflare/dns/${ID}` })
  expect(await screen.findByText("Only admins can see this page.")).toBeTruthy()
  expect(calls.filter((c) => c.path.includes("cloudflare."))).toEqual([])
})
