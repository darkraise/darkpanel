import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import type { AuditEntry } from "@/api/types"
import { formatDay } from "@/lib/format"
import { expectNoAxeViolations, focusedName, tabSequence } from "@/test/a11y"
import { renderWithProviders, stubFetch, type FetchCall, type StubResponse } from "@/test/utils"
import { AuditPage } from "./audit"

// A day has its year once that is over.
const OCT_19 = formatDay("2026-10-19T12:00:00Z")

const AUDIT = "POST /api/v1/actions/core.audit.list/v1/read"

function entry(id: string, action: string, extra: Partial<AuditEntry> = {}): AuditEntry {
  return {
    id, at: "2026-10-19T12:00:00Z", actor: "user:u1", hostId: null, action, version: 1, phase: "apply",
    changeId: null, input: {}, result: "ok", errorCode: null, source: "127.0.0.1", ...extra,
  }
}

function pages(call: FetchCall): StubResponse {
  const input = (call.body as { input: { before?: string } }).input
  return input.before === undefined
    ? { body: { output: { entries: [entry("a2", "core.token.create", { hostId: "h1", changeId: "c2" })], nextBefore: "a2" } } }
    : { body: { output: { entries: [entry("a1", "core.auth.login", { result: "error", errorCode: "auth.invalid_credentials" })], nextBefore: null } } }
}

const failure: StubResponse = { status: 500, body: { type: "about:blank", title: "Internal", status: 500, detail: "older page failed", code: "internal" } }

test("the audit log passes axe with entries, a linked change and a failed result", async () => {
  stubFetch({ [AUDIT]: pages })
  const { container } = renderWithProviders(<AuditPage />)
  await screen.findByText("Create an API token")
  await expectNoAxeViolations(container)
  await userEvent.setup().click(screen.getByRole("button", { name: "Load older entries" }))
  await screen.findByText("Sign in")
  await expectNoAxeViolations(container)
})

test("the audit log passes axe while it loads", async () => {
  stubFetch({ [AUDIT]: () => new Promise<StubResponse>(() => undefined) })
  const { container } = renderWithProviders(<AuditPage />)
  await screen.findByLabelText("Loading the audit log")
  await expectNoAxeViolations(container)
})

test("the empty audit log passes axe", async () => {
  stubFetch({ [AUDIT]: { body: { output: { entries: [], nextBefore: null } } } })
  const { container } = renderWithProviders(<AuditPage />)
  await screen.findByText("No audit entries yet")
  await expectNoAxeViolations(container)
})

test("the audit log passes axe when the first page fails", async () => {
  stubFetch({ [AUDIT]: failure })
  const { container } = renderWithProviders(<AuditPage />)
  expect((await screen.findByRole("alert")).textContent).toBe("older page failed")
  await expectNoAxeViolations(container)
})

test("the audit log passes axe when an older page fails beside the loaded entries", async () => {
  stubFetch({ [AUDIT]: (call) => ((call.body as { input: { before?: string } }).input.before === undefined ? pages(call) : failure) })
  const { container } = renderWithProviders(<AuditPage />)
  await screen.findByText("Create an API token")
  await userEvent.setup().click(screen.getByRole("button", { name: "Load older entries" }))
  expect((await screen.findByRole("alert")).textContent).toBe("older page failed")
  await expectNoAxeViolations(container)
})

test("the keyboard reaches the change link and then the load button", async () => {
  stubFetch({ [AUDIT]: pages })
  renderWithProviders(<AuditPage />)
  const user = userEvent.setup()
  await screen.findByText("Create an API token")
  expect(await tabSequence(user, 5)).toEqual(["On host", "User", "Action", "Create an API token", "Load older entries"])
})

test("the audit log has a level-one heading, a named timeline and the page title Audit log", async () => {
  stubFetch({ [AUDIT]: pages })
  renderWithProviders(<AuditPage />)
  await screen.findByText("Create an API token")
  expect(screen.getAllByRole("heading", { level: 1 }).map((h) => h.textContent)).toEqual(["Audit log"])
  const item = within(screen.getByRole("list", { name: OCT_19 })).getByRole("listitem")
  expect(within(item).getByRole("img", { name: "Succeeded" })).toBeTruthy()
  expect(within(item).getByLabelText("Actor: user:u1")).toBeTruthy()
  expect(within(item).getByLabelText("Host: h1")).toBeTruthy()
  expect(item.querySelector("time")?.getAttribute("dateTime")).toBe("2026-10-19T12:00:00Z")
  expect(document.title).toBe("Audit log · Darkpanel")
})

test("loading the last page leaves the keyboard focus in the log, on the end of the list", async () => {
  stubFetch({ [AUDIT]: pages })
  renderWithProviders(<AuditPage />)
  const user = userEvent.setup()
  await screen.findByText("Create an API token")
  screen.getByRole("button", { name: "Load older entries" }).focus()
  await user.keyboard("{Enter}")
  await screen.findByText("Sign in")
  await waitFor(() => expect(screen.queryByRole("button", { name: "Load older entries" })).toBeNull())
  expect(document.activeElement).not.toBe(document.body)
  expect(document.activeElement?.textContent).toBe("No older entries.")
})

// Whether the browser also keeps focus on a button while it is disabled for loading is up to the browser; this
// pins that the button has it again when the load ends.
test("the load button has the focus again after a page that is not the last", async () => {
  stubFetch({
    [AUDIT]: (call) => {
      const before = (call.body as { input: { before?: string } }).input.before
      if (before === undefined) return { body: { output: { entries: [entry("a3", "core.token.create")], nextBefore: "a3" } } }
      if (before === "a3") return { body: { output: { entries: [entry("a2", "core.auth.login")], nextBefore: "a2" } } }
      return { body: { output: { entries: [entry("a1", "core.auth.logout")], nextBefore: null } } }
    },
  })
  renderWithProviders(<AuditPage />)
  const user = userEvent.setup()
  await screen.findByText("Create an API token")
  screen.getByRole("button", { name: "Load older entries" }).focus()
  await user.keyboard("{Enter}")
  await screen.findByText("Sign in")
  await waitFor(() => expect(focusedName()).toBe("Load older entries"))
})
