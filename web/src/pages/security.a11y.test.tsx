import { screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, test, vi } from "vitest"
import type { Session } from "@/api/types"
import * as fx from "@/modules/baseline-fixtures"
import type { Row } from "@/modules/baseline/types"
import { expectNoAxeViolations } from "@/test/a11y"
import { adminSession, makeHost, memberSession, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { SecurityPage } from "./security"

const ok = (hosts: unknown[]): StubResponse => ({ body: { output: { hosts } } })
const rows = (hosts: Row[]) => ok(hosts)
const table = () => screen.findByRole("table", { name: "Hosts" })

const states: [string, StubHandler, reports: StubHandler, Session, reach: () => Promise<unknown>][] = [
  ["loading", ok([makeHost()]), () => new Promise(() => {}), adminSession, () => screen.findByRole("status", { name: "Loading the hosts" })],
  ["the read failed", ok([makeHost()]), { status: 503, body: { status: 503, code: "unavailable", detail: "busy" } }, adminSession, () => screen.findByText(/Couldn't load the security checks/)],
  ["checked hosts", ok([makeHost()]), rows(fx.fleetDefault), adminSession, table],
  ["hosts without a report", ok([makeHost()]), rows(fx.fleetUnchecked), memberSession("read"), table],
  ["old reports", ok([makeHost()]), rows(fx.fleetOld), adminSession, table],
  ["long names", ok([makeHost()]), rows(fx.fleetWorst.slice(0, 12)), adminSession, table],
  ["no match", ok([makeHost()]), rows(fx.fleetWorst.slice(0, 12)), adminSession, async () => {
    await userEvent.setup().type(await screen.findByRole("textbox", { name: "Filter hosts" }), "web")
    await screen.findByText("No host matches “web”")
  }],
  ["no hosts, an admin", ok([]), rows([]), adminSession, () => screen.findByText("Add host")],
  ["no hosts, a member", { status: 403, body: { status: 403, code: "auth.forbidden", detail: "no" } }, rows([]), memberSession(), () => screen.findByText("No hosts yet")],
]

beforeEach(() => void vi.useFakeTimers({ toFake: ["Date"], now: Date.parse(fx.baselineNow) }))
afterEach(() => {
  document.documentElement.classList.remove("dark")
  vi.useRealTimers()
})

describe.each(["light", "dark"])("the page Security in %s", (theme) => {
  test.each(states)("has no axe violation: %s", async (_, hosts, reports, session, reach) => {
    document.documentElement.classList.toggle("dark", theme === "dark")
    stubFetch({ "POST /api/v1/actions/core.host.list/v1/read": hosts, "POST /api/v1/actions/baseline.report.list/v1/read": reports })
    const { container } = renderWithProviders(<SecurityPage />, { session })
    await reach()
    await expectNoAxeViolations(container)
  })
})
