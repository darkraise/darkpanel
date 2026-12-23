import { act, screen, waitFor, within } from "@testing-library/react"
import { Route, Routes } from "react-router"
import { afterEach, beforeEach, expect, test, vi } from "vitest"
import type { Session } from "@/api/types"
import { MONITORS_QUERY_KEY } from "@/api/client"
import { formatClock, formatDay } from "@/lib/format"
import { adminSession, memberSession, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import * as fx from "./fixtures"
import MonitorsRoutes from "./routes"
import type { Range } from "./types"

const read = (name: string) => `POST /api/v1/actions/${name}/v1/read`
const ok = (output: unknown): StubResponse => ({ body: { output } })

function show(name: keyof typeof fx.pages, { session = adminSession, get }: { session?: Session; get?: StubHandler } = {}) {
  const { details, events } = fx.pages[name]
  stubFetch({
    [read("monitors.monitor.get")]: get ?? ok(details),
    [read("monitors.monitor.events")]: ok(events),
    [read("monitors.monitor.history")]: ({ body }) => ok(fx.historyOf((body as { input: { range: Range } }).input.range, details.monitor)),
  })
  return renderWithProviders(
    <Routes>
      <Route path="/monitors/*" element={<MonitorsRoutes />} />
    </Routes>,
    { path: `/monitors/${details.monitor.id}`, session },
  )
}

const title = (name: string) => screen.findByRole("heading", { level: 1, name })
const tiles = () => within(screen.getByRole("region", { name: "Uptime" })).getAllByRole("group").map((t) => t.textContent)
const headings = () => screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent)

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"], now: new Date(fx.monitorsNow) })
})
afterEach(() => {
  vi.useRealTimers()
})

test("a monitor that is an hour old says since when it is measured", async () => {
  show("young")
  await title("docs")
  const since = `since ${formatClock("2026-12-22T13:33:00Z")}`
  expect(tiles()).toEqual(["24 hours", "7 days", "30 days", "90 days"].map((range) => `100 %${range}Measured 100 %No downtime${since}`))
  const today = formatDay("2026-12-22")
  expect(headings()).toContain(`Since ${today}, in UTC`)
  expect(screen.getByText(`No downtime since ${today}.`)).toBeTruthy()
})

test("one that is older names each range, and its days with downtime", async () => {
  show("up")
  await title("shop")
  expect(tiles()).toEqual([
    "100 %24 hoursMeasured 100 %No downtime",
    "100 %7 daysMeasured 100 %No downtime",
    "99.97 %30 daysMeasured 99 %Down 12 min",
    "99.89 %90 daysMeasured 99 %Down 2 h 17 min",
  ])
  expect(headings()).toEqual(["Response", "Last 90 days, in UTC", "Certificate", "What happened", "Settings"])
  expect(screen.getByRole("img", { name: "Last 90 days, in UTC: 87 up, 2 with downtime, 1 paused" })).toBeTruthy()
  expect(screen.getByLabelText(`${formatDay("2026-12-13")}: 12 min`)).toBeTruthy()
  expect(await screen.findByText("14 of 1398 checks failed in the last 24 hours.")).toBeTruthy()
})

test.each<[string, keyof typeof fx.pages, Session, string[]]>([
  ["a viewer has no button", "viewer", memberSession("read"), []],
  ["an operator can check", "operator", memberSession("operate"), ["Check now"]],
  ["an admin can do everything", "up", adminSession, ["Check now", "Actions for shop"]],
  ["Resume stands in place of Check now while it is paused", "paused", adminSession, ["Resume", "Actions for printer"]],
])("%s", async (_, name, session, buttons) => {
  show(name, { session })
  const { monitor } = fx.pages[name].details
  await title(monitor.name)
  expect(screen.getAllByRole("link", { name: "All monitors" })).toHaveLength(1)
  expect(screen.queryAllByRole("button").map((b) => b.getAttribute("aria-label") ?? b.textContent)).toEqual(buttons)
})

test("the button keeps the focus when the monitor was resumed", async () => {
  const { details } = fx.pages.paused
  let answer = ok(details)
  const { client } = show("paused", { get: () => answer })
  await title("printer")
  screen.getByRole("button", { name: "Resume" }).focus()
  answer = ok({ ...details, monitor: { ...details.monitor, state: "waiting", pausedUntil: null } })
  await act(() => client.invalidateQueries({ queryKey: MONITORS_QUERY_KEY }))
  expect(document.activeElement).toBe(await screen.findByRole("button", { name: "Check now" }))
})

test("an unknown monitor leads back to the list", async () => {
  show("up", { get: { status: 404, body: { type: "about:blank", title: "Not found", status: 404, detail: "there is no such monitor", code: "not_found" } } })
  expect(await screen.findByText("No such monitor")).toBeTruthy()
  expect(screen.getByRole("link", { name: "All monitors" }).getAttribute("href")).toBe("/monitors")
})

test("after a failed refresh the monitor stays under the error", async () => {
  let answer: StubResponse = ok(fx.pages.up.details)
  const { client } = show("up", { get: () => answer })
  await title("shop")
  answer = { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "The controller is busy; try again", code: "unavailable" } }
  await act(() => client.invalidateQueries({ queryKey: MONITORS_QUERY_KEY }))
  expect(await screen.findByText("Couldn't load the monitor: The controller is busy; try again")).toBeTruthy()
  await waitFor(() => expect(tiles()).toHaveLength(4))
})
