import { screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import * as fx from "@/modules/baseline-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { ReportPage } from "./report-page"
import type { Report } from "./types"

const ok = (report: Report): StubResponse => ({ body: { output: report } })
const table = (name: string) => () => screen.findByRole("table", { name })
const text = (said: RegExp | string) => () => screen.findByText(said)

// Each state: what the read answers, the caller's scope and what shows it.
const states: [string, StubHandler, Scope, () => Promise<unknown>][] = [
  ["loading", () => new Promise(() => {}), "admin", () => screen.findByRole("status", { name: "Loading the security check" })],
  ["the read failed", { status: 503, body: { status: 503, code: "unavailable", detail: "busy" } }, "admin", text(/Couldn't load the security check/)],
  ["findings of every severity", ok(fx.reportDefault), "admin", table("Open findings")],
  ["a viewer", ok(fx.reportMember), "read", table("Open findings")],
  ["nothing open", ok(fx.reportClean), "admin", () => screen.findByRole("heading", { name: "Nothing open" })],
  ["checks unknown", ok(fx.reportUnknown), "admin", text("Nothing open, 12 checks unknown")],
  ["62 of a kind", ok(fx.reportMany), "admin", text("and 12 more of this kind")],
  ["not confirmed", ok(fx.reportUnconfirmed), "admin", table("Open findings")],
  ["never checked", ok(fx.reportNever), "admin", text("The first check starts as soon as the host is connected.")],
  ["the first check failed", ok(fx.reportFirstFailed), "admin", text("The first check failed")],
  ["a check runs", ok(fx.reportRunning), "operate", text("Checking, up to 4 min")],
  ["the last check failed", ok(fx.reportFailed), "admin", text(/^The last check failed 2 min ago/)],
  ["an old report", ok(fx.reportOldClean), "admin", text("Old report")],
  ["revoked", ok(fx.reportRevoked), "admin", text("This host is revoked. It is not checked any more.")],
  ["the sheet of a finding", ok(fx.reportDefault), "admin", async () => {
    await userEvent.setup().click(await screen.findByRole("button", { name: "eth0 accepts forged sender addresses" }))
    await screen.findByRole("button", { name: "Accept…" })
  }],
]

beforeEach(() => void vi.useFakeTimers({ toFake: ["Date"], now: Date.parse(fx.baselineNow) }))
afterEach(() => {
  document.documentElement.classList.remove("dark")
  vi.useRealTimers()
})

describe.each(["light", "dark"])("the tab Security in %s", (theme) => {
  test.each(states)("has no axe violation: %s", async (_, answer, scope, shown) => {
    document.documentElement.classList.toggle("dark", theme === "dark")
    stubFetch({ "POST /api/v1/actions/baseline.report.get/v1/read": answer })
    const { container } = renderWithProviders(<ReportPage hostId="h1" />, { hostScope: scope })
    await shown()
    await expectNoAxeViolations(container)
    for (const dialog of document.querySelectorAll("[role=dialog]")) await expectNoAxeViolations(dialog)
  })
})
