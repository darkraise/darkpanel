import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { expect, test } from "vitest"
import type { DnsState } from "../../../../e2e/dns-fixtures"
import { expectNoAxeViolations, focusedName, tabSequence } from "@/test/a11y"
import { actionPath, refusedWith, stubDns } from "@/test/dns-stubs"
import { renderWithProviders, type StubHandler } from "@/test/utils"
import CloudflareGlobal from "../global"
import * as fx from "./fixtures"

const ZONE = `/cloudflare/dns/${fx.domains.default.details.zone.id}`

function show(path: string, own: Record<string, StubHandler> = {}, state?: DnsState) {
  stubDns(state, own)
  const page = renderWithProviders(
    <Routes>
      <Route path="/cloudflare/*" element={<CloudflareGlobal />} />
    </Routes>,
    { path },
  )
  return { ...page, user: userEvent.setup() }
}

const never: StubHandler = () => new Promise(() => undefined)
const down = refusedWith(502, "cloud.unavailable", "Provider unavailable")
const none = refusedWith(409, "cloud.not_connected", "no Cloudflare account is connected")
const [ZONES, RECORDS] = ["cloudflare.zone.list", "cloudflare.record.list"].map((action) => actionPath(action, "read")) as [string, string]

test.each<[what: string, path: string, own: Record<string, StubHandler>, state: DnsState | undefined, seen: string]>([
  ["the domains", "/cloudflare/dns", {}, undefined, "Only domains the token may read are listed."],
  ["no domain", "/cloudflare/dns", { [ZONES]: { body: { output: fx.zonesNone } } }, undefined, "The token sees no domains"],
  ["domains that could not be read", "/cloudflare/dns", { [ZONES]: down }, undefined, "Couldn't load the domains: Cloudflare did not answer. Try again."],
  ["domains without an account", "/cloudflare/dns", { [ZONES]: none }, undefined, "No Cloudflare account is connected"],
  ["a domain", ZONE, {}, undefined, "Showing 35 of 35 records"],
  ["a domain without records", ZONE, {}, "empty", "No records yet"],
  ["a domain with a notice", ZONE, {}, "moved", "These records are unused."],
  ["a domain that could not be read", ZONE, { [RECORDS]: down }, undefined, "Couldn't load the records: Cloudflare did not answer. Try again."],
  ["a domain without an account", ZONE, { [RECORDS]: none }, undefined, "No Cloudflare account is connected"],
])("%s passes the axe checks", async (_, path, own, state, seen) => {
  const { container } = show(path, own, state)
  expect(await screen.findByText(seen)).toBeTruthy()
  await expectNoAxeViolations(container)
})

test.each([
  ["/cloudflare/dns", ZONES, "Loading domains"],
  [ZONE, RECORDS, "Loading records"],
])("%s says that it loads", async (path, read, label) => {
  const { container } = show(path, { [read]: never })
  expect(await screen.findByRole("status", { name: label })).toBeTruthy()
  await expectNoAxeViolations(container)
})

test("Tab goes from the domain to its records", async () => {
  const { user } = show(ZONE)
  await screen.findByRole("button", { name: "Recent changes" })
  screen.getByRole("link", { name: "DNS" }).focus()
  expect(await tabSequence(user, 9)).toEqual([
    "All domains", "Add record", "Refresh", "Recent changes", "Download a copy", "Find records", "Type", "DNS records table", "Actions for the A record example.com",
  ])
}, 20_000)

// namesTwice are the names that more than one button or link on the page has, which axe
// does not mind.
function namesTwice(): string[] {
  const names: string[] = []
  for (const role of ["button", "link"]) screen.queryAllByRole(role, { name: (name) => names.push(name) > 0 })
  expect(names.length).toBeGreaterThan(10)
  return names.filter((name, i) => name === "" || names.indexOf(name) !== i)
}

test("every control of a domain and of its recent changes has a name of its own", async () => {
  // The second change of a record that day.
  const { details } = fx.domains.default
  const [first, ...rest] = details.changes
  const changes = [{ ...first!, changeId: "01MA9N5CG00000000000000099", at: "2026-12-20T12:07:00Z" }, first!, ...rest]
  const { user } = show(ZONE, { [actionPath("cloudflare.zone.get", "read")]: { body: { output: { ...details, changes } } } })
  const open = await screen.findByRole("button", { name: "Recent changes" })
  expect(namesTwice()).toEqual([])
  await user.click(open)
  await screen.findByRole("dialog", { name: "Recent changes" })
  expect(namesTwice()).toEqual([])
}, 20_000)

test.each<[item: string, dialog: string]>([
  ["Details", "mail.example.com"],
  ["Edit", "Edit mail.example.com"],
  ["Delete", "Delete A record mail.example.com"],
])("%s of a record opens a dialog that passes the axe checks, and Escape leads back to its menu", async (item, name) => {
  const { user } = show(ZONE)
  await user.click(await screen.findByRole("button", { name: "Actions for the A record mail.example.com" }))
  await user.click(await screen.findByRole("menuitem", { name: item }))
  const dialog = await screen.findByRole("dialog", { name })
  if (item === "Delete") await screen.findByLabelText("Planned changes")
  await expectNoAxeViolations(dialog)
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  await waitFor(() => expect(focusedName()).toBe("Actions for the A record mail.example.com"))
})

test("a form passes the axe checks with the address of a host and an error, and its review does with a failed guard", async () => {
  const wrong = fx.refused.content
  const plans = [refusedWith(400, wrong.code, wrong.message, wrong.fields), { body: fx.plans.guard }]
  const { user } = show(ZONE, {
    [actionPath("cloudflare.record.create", "plan")]: () => plans.shift()!,
    "GET /api/v1/hosts/h-vps-1/resources/hostinfo/summary": { body: { publicAddresses: ["203.0.113.7", "203.0.113.8"] } },
  })
  await user.click(await screen.findByRole("button", { name: "Add record" }))
  await user.click(await screen.findByRole("button", { name: "Use a host's address" }))
  await user.click(await screen.findByRole("menuitem", { name: "vps-1" }))
  await screen.findByRole("combobox", { name: "Address of vps-1" })
  await user.click(screen.getByRole("button", { name: "Review change" }))
  await screen.findByText(wrong.message)
  await expectNoAxeViolations(screen.getByRole("dialog", { name: "Add record" }))
  await user.click(screen.getByRole("button", { name: "Review change" }))
  const review = await screen.findByRole("dialog", { name: "Add A record example.com" })
  expect(screen.getByRole("checkbox", { name: "Override cloudflare.origin" })).toBeTruthy()
  await expectNoAxeViolations(review)
})

test("the recent changes pass the axe checks, and Escape leads back to their button", async () => {
  const { user } = show(ZONE)
  await user.click(await screen.findByRole("button", { name: "Recent changes" }))
  await expectNoAxeViolations(await screen.findByRole("dialog", { name: "Recent changes" }))
  await user.keyboard("{Escape}")
  await waitFor(() => expect(focusedName()).toBe("Recent changes"))
})
