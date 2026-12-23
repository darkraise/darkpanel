import { act, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest"
import type { Host, Session } from "@/api/types"
import { MONITORS_QUERY_KEY } from "@/api/client"
import { DayStrip } from "@/components/visual/day-strip"
import { formatDay } from "@/lib/format"
import { expectNoAxeViolations } from "@/test/a11y"
import { adminSession, memberSession, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import * as fx from "./fixtures"
import MonitorsRoutes from "./routes"
import type { MonitorList, Range } from "./types"

const read = (name: string) => `POST /api/v1/actions/${name}/v1/read`
const ok = (output: unknown): StubResponse => ({ body: { output } })
const busy: StubResponse = { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "The controller is busy; try again", code: "unavailable" } }
const unknown: StubResponse = { status: 404, body: { type: "about:blank", title: "Not found", status: 404, detail: "there is no such monitor", code: "not_found" } }
const hang: StubHandler = () => new Promise(() => undefined)

type Client = ReturnType<typeof renderWithProviders>["client"]

interface State {
  path?: string
  session?: Session
  hosts?: Host[]
  // What the state's own read answers; answers after the first are later ones.
  answers: StubHandler[]
  // Is on the page once the state is reached.
  text: string | RegExp
  then?: (client: Client) => Promise<void>
}

const again = (client: Client) => act(() => client.invalidateQueries({ queryKey: MONITORS_QUERY_KEY }))
const some = (list: MonitorList): StubHandler[] => [ok({ ...list, monitors: list.monitors.slice(0, 16) })]
const operator = { session: memberSession("operate"), hosts: fx.memberHosts("operate") }
const viewer = { session: memberSession("read"), hosts: fx.memberHosts("read") }

const LIST: Record<string, State> = {
  loading: { answers: [hang], text: "Monitors" },
  error: { answers: [busy], text: "Couldn't load the monitors: The controller is busy; try again" },
  stale: { answers: [...some(fx.lists.default), busy], text: "shop", then: again },
  empty: { answers: some(fx.lists.empty), text: "No monitors yet" },
  "empty for a member": { ...viewer, answers: some(fx.lists.emptyMember), text: "No monitors on your hosts" },
  "without a host": { ...viewer, hosts: [], answers: [], text: "No hosts yet" },
  default: { answers: some(fx.lists.default), text: "Failed 1 of 3 checks: no answer within 10 s" },
  "places with problems": { answers: some(fx.lists.problems), text: "and 3 more hosts" },
  "not running": { answers: some(fx.lists.notRunning), text: "Checks are not running. Nothing is measured until they start again." },
  "no channel": { answers: some(fx.lists.noChannel), text: "No channel takes the alerts of 3 monitors." },
  "filtered by host": { path: "?host=h-web-1", answers: some(fx.lists.default), text: /^Pause these/ },
  "no match": { path: "?q=zzz", answers: some(fx.lists.default), text: "No monitor matches" },
  operator: { ...operator, answers: some(fx.lists.operator), text: "shop" },
  viewer: { ...viewer, answers: some(fx.lists.viewer), text: "shop" },
  "worst case": { answers: some(fx.lists.worst), text: "and 3 more hosts" },
}

const PAGE: Record<string, State> = {
  loading: { answers: [hang], text: "All monitors" },
  error: { answers: [busy], text: "Couldn't load the monitor: The controller is busy; try again" },
  unknown: { answers: [unknown], text: "No such monitor" },
  ...Object.fromEntries(
    Object.entries(fx.pages).map(([name, { details }]): [string, State] => [
      name,
      { ...(name === "operator" ? operator : name === "viewer" ? viewer : {}), answers: [ok(details)], text: details.monitor.name },
    ]),
  ),
}

// audit shows a state and runs axe on it. own is the read its answers are of.
async function audit(path: string, own: string, { session = adminSession, hosts = fx.monitorHosts, answers, text, then }: State, others: Record<string, StubHandler> = {}) {
  let n = 0
  stubFetch({
    [read("core.host.list")]: ok({ hosts }),
    ...others,
    [read(own)]: (call) => {
      const answer = answers[Math.min(n++, answers.length - 1)]!
      return typeof answer === "function" ? answer(call) : answer
    },
  })
  const { container, client } = renderWithProviders(
    <Routes>
      <Route path="/monitors/*" element={<MonitorsRoutes />} />
    </Routes>,
    { path, session },
  )
  await screen.findAllByText(text)
  await then?.(client)
  await expectNoAxeViolations(container)
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"], now: new Date(fx.monitorsNow) })
})
afterEach(() => {
  vi.useRealTimers()
  document.documentElement.classList.remove("dark")
})

describe.each(["light", "dark"])("no axe violations in %s", (theme) => {
  beforeEach(() => void document.documentElement.classList.toggle("dark", theme === "dark"))

  test.each(Object.entries(LIST))("in the list: %s", async (_, state) => {
    await audit(`/monitors${state.path ?? ""}`, "monitors.monitor.list", state)
  }, 20_000)

  test.each(Object.entries(PAGE))("on the page of a monitor: %s", async (name, state) => {
    const { details, events } = fx.pages[name as keyof typeof fx.pages] ?? fx.pages.up
    await audit(`/monitors/${details.monitor.id}`, "monitors.monitor.get", state, {
      [read("monitors.monitor.events")]: ok(events),
      [read("monitors.monitor.history")]: ({ body }) => ok(fx.historyOf((body as { input: { range: Range } }).input.range, details.monitor)),
    })
    if (name in fx.pages) await screen.findAllByRole("row")
  }, 20_000)
})

test("a menu of a row passes axe", async () => {
  await audit("/monitors", "monitors.monitor.list", {
    ...LIST.default!,
    then: async () => {
      await userEvent.setup().click(screen.getByRole("button", { name: "Actions for shop" }))
      await expectNoAxeViolations(screen.getByRole("menu"))
    },
  })
})

test("the strip of days carries them as text, and tells them apart by more than colour", () => {
  const { container } = render(<DayStrip days={fx.pages.worst.details.days} label="Last 90 days, in UTC" />)
  expect(screen.getByRole("img", { name: "Last 90 days, in UTC: 16 up, 44 with downtime, 15 not measured, 15 paused" })).toBeTruthy()
  const looks = Object.fromEntries([...container.querySelectorAll<HTMLElement>("[data-day]")].map((bar) => [bar.dataset.day, [...bar.children].map((part) => /\bh-\S+/.exec(part.className)?.[0] ?? "part")]))
  expect(looks).toEqual({ up: ["h-full"], down: ["part", "part"], unmeasured: ["h-1/2"], paused: ["h-1"] })
  expect(container.querySelector("[title]")!.getAttribute("title")).toMatch(new RegExp(`^${formatDay(fx.pages.worst.details.days[0]!.day)}: `))
})
