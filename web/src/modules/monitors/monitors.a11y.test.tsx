import type { ReactElement } from "react"
import { act, render, screen, within } from "@testing-library/react"
import userEvent, { type UserEvent } from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest"
import type { Host, Session } from "@/api/types"
import { MONITORS_QUERY_KEY } from "@/api/client"
import { DayStrip } from "@/components/visual/day-strip"
import { formatDay } from "@/lib/format"
import { expectNoAxeViolations } from "@/test/a11y"
import { adminSession, memberSession, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import * as fx from "./fixtures"
import { MonitorForm } from "./monitor-form"
import { PauseDialog } from "./pause-dialog"
import MonitorsRoutes from "./routes"
import { SuggestDialog } from "./suggest-dialog"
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
  "a channel for critical alerts only": { answers: some(fx.lists.criticalOnly), text: "No channel takes the certificate warnings of 2 monitors." },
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
  stale: {
    answers: [ok(fx.pages.up.details), busy], text: "shop",
    then: async (client) => {
      await again(client)
      await screen.findByText("Couldn't load the monitor: The controller is busy; try again")
      screen.getByRole("region", { name: "Uptime" })
    },
  },
  ...Object.fromEntries(
    Object.entries(fx.pages).map(([name, { details }]): [string, State] => [
      name,
      { ...(name === "operator" ? operator : name === "viewer" ? viewer : {}), answers: [ok(details)], text: details.monitor.name },
    ]),
  ),
}

interface DialogState {
  ui: ReactElement
  hosts?: Host[]
  routes?: Record<string, StubHandler>
  // Is in the dialog once it has loaded, and once then has reached the state.
  ready?: string
  text?: string | RegExp
  then?: (user: UserEvent, dialog: ReturnType<typeof within>) => Promise<void>
}

const frame = { hidden: false, onCancel: () => undefined, onReview: () => undefined }
const add = <MonitorForm {...frame} />
const suggest = <SuggestDialog {...frame} list={fx.lists.default} onAdd={() => undefined} />
const TEST = read("monitors.monitor.test")
const SUGGEST = read("monitors.suggestion.list")
const known = (list: object) => ({ [SUGGEST]: ok(list) })
const press = (name: string): DialogState["then"] => (user, dialog) => user.click(dialog.getByRole("button", { name }))
const choose = (label: string, option: string): DialogState["then"] => async (user, dialog) => {
  await user.click(dialog.getByRole("combobox", { name: label }))
  await user.click(screen.getByRole("option", { name: option }))
}
const test1: DialogState["then"] = async (user, dialog) => {
  await user.type(dialog.getByRole("textbox", { name: "Address" }), "https://shop.example.com")
  await user.click(dialog.getByRole("button", { name: "Test" }))
}
const both = (first: DialogState["then"], second: DialogState["then"]): DialogState["then"] => async (user, dialog) => {
  await first?.(user, dialog)
  await second?.(user, dialog)
}

const DIALOGS: Record<string, DialogState> = {
  "add a website": { ui: add, text: "Follow redirects" },
  "add a port": { ui: add, then: choose("What to check", "TCP port"), text: "Such as db.example.com:5432" },
  "add a certificate": { ui: add, then: choose("What to check", "Certificate"), text: "Name to ask for (optional)" },
  "add a ping": { ui: add, then: choose("What to check", "Ping"), text: "Such as 192.168.1.1 or nas.lan" },
  edit: { ui: <MonitorForm {...frame} monitor={fx.pages.up.details.monitor} />, routes: { [read("monitors.monitor.get")]: ok(fx.pages.up.details) }, text: "Anybody in between could answer for it." },
  "loading a monitor": { ui: <MonitorForm {...frame} monitor={fx.pages.up.details.monitor} />, routes: { [read("monitors.monitor.get")]: hang }, ready: "Edit shop" },
  "field errors": { ui: add, then: press("Review change"), text: "Enter the address" },
  "a test that runs": { ui: add, routes: { [TEST]: hang }, then: test1, text: "Testing from control-1…" },
  "a test that passed": { ui: add, routes: { [TEST]: ok(fx.tests.passed) }, then: test1, text: /^Passed: 200 in 120 ms/ },
  "a test that failed": { ui: add, routes: { [TEST]: ok(fx.tests.failed) }, then: test1, text: "Failed: the server answered 503." },
  "a test that did not run": { ui: add, routes: { [TEST]: ok(fx.tests.notRun) }, then: test1, text: "The test could not run: web-1 is offline." },
  timing: { ui: add, then: press("Timing"), text: "Failed checks in a row." },
  "the same host twice": { ui: add, then: choose("Belongs to", "control-1"), text: "When control-1 is down, this monitor is silent. Another host can check it." },
  "500 hosts to choose from": {
    ui: add, hosts: fx.manyHosts,
    then: async (user, dialog) => {
      await user.click(dialog.getByRole("combobox", { name: "Checked from" }))
      expect(screen.getAllByRole("option")).toHaveLength(500)
      await expectNoAxeViolations(screen.getByRole("listbox"))
      await user.keyboard("{Escape}")
    },
  },
  "no host can check": { ui: add, hosts: fx.noPlaces, text: "No host can check now" },
  "asking for suggestions": { ui: suggest, routes: { [SUGGEST]: hang }, ready: "Asking your hosts…" },
  "suggestions that cannot be read": { ui: suggest, routes: { [SUGGEST]: busy }, ready: "Couldn't load the suggestions: The controller is busy; try again" },
  suggestions: { ui: suggest, routes: known(fx.suggestions.default), ready: "Cloudflare tunnel, Nginx Proxy Manager on web-1" },
  "suggestions that were tested": {
    ui: suggest, routes: { ...known(fx.suggestions.default), [TEST]: ok(fx.testsOf(fx.suggestions.default.suggestions.map((s) => s.name))) }, ready: "git.example.com",
    then: both(press("Select all"), press("Test selected")), text: "The server answered 404",
  },
  "what the suggestions leave out": { ui: suggest, routes: known(fx.suggestions.notes), ready: "web-3 did not answer, so its names are missing." },
  "no room for all suggestions": {
    ui: <SuggestDialog {...frame} list={{ ...fx.lists.crowded, places: fx.lists.crowded.places.map((p) => ({ ...p, monitors: 198 })) }} onAdd={() => undefined} />,
    routes: known(fx.suggestions.default), ready: "git.example.com", then: press("Select all"), text: "control-1 has room for 2 more",
  },
  "nothing to suggest": { ui: suggest, routes: known(fx.suggestions.none), ready: "Nothing new to suggest" },
  "the most suggestions": { ui: suggest, routes: known({ ...fx.suggestions.worst, suggestions: fx.suggestions.worst.suggestions.slice(0, 16) }), ready: "40 proxy hosts are turned off." },
  "pause one": { ui: <PauseDialog {...frame} monitors={fx.lists.default.monitors.slice(0, 1)} />, ready: "Until I resume it" },
  "pause eight": { ui: <PauseDialog {...frame} monitors={fx.lists.default.monitors.slice(0, 8)} />, ready: "Pause 8 monitors" },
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

  test.each(Object.entries(DIALOGS))("in a dialog: %s", async (_, { ui, hosts = fx.formHosts, routes, ready = "Address", text, then }) => {
    stubFetch({ [read("core.host.list")]: ok({ hosts }), ...routes })
    renderWithProviders(ui)
    await screen.findAllByText(ready)
    await then?.(userEvent.setup(), within(screen.getByRole("dialog")))
    if (text !== undefined) await screen.findAllByText(text)
    await expectNoAxeViolations(screen.getByRole("dialog"))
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
