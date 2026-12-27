import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest"
import type { Host, Session } from "@/api/types"
import { MONITORS_QUERY_KEY } from "@/api/client"
import { formatClock } from "@/lib/format"
import { focusedName } from "@/test/a11y"
import { adminSession, discardForm, type FetchCall, makePlan, memberSession, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import * as fx from "./fixtures"
import MonitorsRoutes from "./routes"
import type { MonitorList } from "./types"

const action = (name: string, op = "read") => `POST /api/v1/actions/${name}/v1/${op}`
const ok = (output: unknown): StubResponse => ({ body: { output } })
const refused = (status: number, code: string, detail: string): StubResponse => ({ status, body: { type: "about:blank", title: "Refused", status, detail, code } })

interface Shown {
  list?: MonitorList
  session?: Session
  hosts?: Host[]
  search?: string
  routes?: Record<string, StubHandler>
}

function show({ list = fx.lists.default, session = adminSession, hosts = fx.monitorHosts, search = "", routes = {} }: Shown = {}) {
  const calls = stubFetch({ [action("monitors.monitor.list")]: ok(list), [action("core.host.list")]: ok({ hosts }), ...routes })
  const view = renderWithProviders(
    <Routes>
      <Route path="/monitors/*" element={<MonitorsRoutes />} />
    </Routes>,
    { path: `/monitors${search}`, session },
  )
  return { ...view, calls }
}

const asked = (calls: FetchCall[], name: string) => calls.filter((c) => c.path.includes(`/actions/${name}/`))
const table = () => screen.findByRole<HTMLTableElement>("table", { name: "Monitors" })
const rows = async () => [...(await table()).rows].slice(1)
const names = async () => (await rows()).map((r) => within(r).getAllByRole("link")[0]!.textContent)
const rowOf = async (name: string) => (await rows()).find((r) => within(r).queryByRole("link", { name }) !== null)!
const menuOf = (name: string) => screen.findByRole("button", { name: `Actions for ${name}` })
const search = () => screen.getByTestId("location").textContent!.split("?")[1] ?? ""

async function itemsOf(name: string) {
  const user = userEvent.setup()
  await user.click(await menuOf(name))
  const items = screen.getAllByRole("menuitem").map((i) => i.textContent)
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("menu")).toBeNull())
  return items
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"], now: new Date(fx.monitorsNow) })
})
afterEach(() => {
  vi.useRealTimers()
})

describe("who may do what", () => {
  test("a viewer has no button for a monitor", async () => {
    show({ list: fx.lists.viewer, session: memberSession("read"), hosts: fx.memberHosts("read") })
    expect(await names()).toEqual(["blog", "wiki", "api", "database", "docs", "shop", "legacy"])
    expect(screen.queryAllByRole("button").map((b) => b.textContent)).toEqual(["Filter"])
    expect(screen.getByText("Websites and services of the hosts you can see.")).toBeTruthy()
    const [monitor, , , , , place] = [...(await rowOf("shop")).cells].map((c) => c.textContent)
    expect([monitor, place]).toEqual(["shopWebsite · https://shop.example.com", "Another host"])
  })

  test("an operator can check, but not what is paused", async () => {
    show({ list: fx.lists.operator, session: memberSession("operate"), hosts: fx.memberHosts("operate") })
    expect(await itemsOf("shop")).toEqual(["Check now"])
    const buttons = screen.getAllByRole("button", { name: /^Actions/ }).map((b) => b.getAttribute("aria-label"))
    expect(buttons.sort()).toEqual(["api", "blog", "database", "docs", "shop", "wiki"].map((n) => `Actions for ${n}`))
  })

  test("an admin can do everything", async () => {
    show()
    expect(await itemsOf("shop")).toEqual(["Check now", "Edit", "Pause", "Delete"])
    expect(await itemsOf("legacy")).toEqual(["Edit", "Resume", "Delete"])
    for (const name of ["Suggest monitors", "Add monitor"]) expect(screen.getByRole("button", { name })).toBeTruthy()
    expect((await rowOf("intranet")).cells[5]!.textContent).toBe("Deleted host")
  })

  test.each<[string, StubResponse]>([
    ["is empty", ok({ hosts: [] })],
    ["is refused", refused(403, "auth.forbidden", "this needs a grant")],
  ])("a member whose host list %s reads why, and no monitor is asked for", async (_, answer) => {
    const { calls } = show({ session: memberSession(), routes: { [action("core.host.list")]: answer } })
    expect(await screen.findByText("No hosts yet")).toBeTruthy()
    expect(screen.getByText("An admin can give you access to hosts.")).toBeTruthy()
    expect(asked(calls, "monitors.monitor.list")).toEqual([])
  })
})

describe("Check now", () => {
  async function check(name: string, answer: StubHandler) {
    let read = 0
    const { calls } = show({
      // The list is not answered a second time: what changes comes from the check.
      routes: { [action("monitors.monitor.list")]: () => (read++ === 0 ? ok(fx.lists.default) : new Promise(() => undefined)), [action("monitors.monitor.check")]: answer },
    })
    const user = userEvent.setup()
    const button = await menuOf(name)
    button.focus()
    await user.keyboard("{Enter}")
    await user.click(await screen.findByRole("menuitem", { name: "Check now" }))
    return { calls, button }
  }
  const said = () => screen.getAllByRole("status").map((s) => s.textContent)

  test.each([
    ["shop", fx.checks.passed, "shop passed: 200 in 120 ms"],
    ["blog", fx.checks.passedOpen, "blog passed: 200 in 120 ms. Up after 1 more passed check."],
    ["shop", fx.checks.failed, "shop failed: no answer within 10 s"],
    ["backup-nas", fx.checks.notChecked, "backup-nas could not be checked: web-2 is offline"],
  ])("of %s says how it went", async (name, result, words) => {
    const { calls } = await check(name, ok({ results: [result] }))
    await waitFor(() => expect(said()).toContain(words))
    expect(asked(calls, "monitors.monitor.check").map((c) => c.body)).toEqual([{ input: { ids: [result.id] } }])
  })

  test("says that no checks run", async () => {
    const text = "the controller runs no checks now, for instance while a restored backup waits for its release"
    await check("shop", refused(409, "monitors.not_running", text))
    await waitFor(() => expect(said()).toContain(`shop could not be checked: ${text}`))
  })

  test("shows that it runs, keeps the focus and changes the row at once", async () => {
    let answer: (r: StubResponse) => void = () => undefined
    const { button } = await check("wiki", () => new Promise((resolve) => (answer = resolve)))
    await waitFor(() => expect([button.getAttribute("aria-busy"), document.activeElement === button]).toEqual(["true", true]))
    expect((await rowOf("wiki")).cells[1]!.textContent).toBe("DownThe server answered 503")
    await act(async () => answer(ok({ results: [fx.checks.recovered] })))
    await waitFor(async () => expect((await rowOf("wiki")).cells[1]!.textContent).toBe("Up"))
    expect([button.isConnected, button.getAttribute("aria-busy"), document.activeElement === button]).toEqual([true, "false", true])
  })

  // A check that is younger than 5 seconds is answered again at once.
  test.each([0, 400])("hands the focus to the list when its answer takes the row out of it after %d ms", async (ms) => {
    let read = 0
    show({
      search: "?state=down",
      routes: {
        [action("monitors.monitor.list")]: () => (read++ === 0 ? ok(fx.lists.default) : new Promise(() => undefined)),
        [action("monitors.monitor.check")]: () => new Promise((resolve) => setTimeout(() => resolve(ok({ results: [fx.checks.recovered] })), ms)),
      },
    })
    const user = userEvent.setup()
    const button = await menuOf("wiki")
    button.focus()
    await user.keyboard("{Enter}")
    const check = await screen.findByRole("menuitem", { name: "Check now" })
    // The menu hands its first entry the focus a moment after it shows.
    await waitFor(() => expect(document.activeElement).toBe(check))
    await user.keyboard("{Enter}")
    await waitFor(() => expect(button.isConnected).toBe(false), { timeout: 3000 })
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("region", { name: "Monitor list" })))
  })
})

describe("the filters", () => {
  test("fold on a phone behind a button that counts the chosen ones", async () => {
    show({ search: "?state=up&host=none" })
    const button = await screen.findByRole("button", { name: "Filter (2)" })
    expect(button.getAttribute("aria-expanded")).toBe("false")
    const choices = document.getElementById(button.getAttribute("aria-controls")!)!
    expect(within(choices).getByRole("combobox", { name: "State" })).toBeTruthy()
    expect(choices.className).toContain("max-sm:hidden")
    await userEvent.setup().click(button)
    expect([button.getAttribute("aria-expanded"), choices.className]).toEqual(["true", "contents"])
  })

  test("follow each tile and notice, and each other", async () => {
    show()
    expect(await names()).toEqual(["blog", "portal", "wiki", "backup-nas", "intranet", "status", "api", "database", "docs", "mail", "router", "shop", "legacy", "printer"])
    const user = userEvent.setup()
    for (const [tile, asks, left] of [
      ["Up: 6", "state=up", ["api", "database", "docs", "mail", "router", "shop"]],
      ["Down: 3", "state=down", ["blog", "portal", "wiki"]],
      ["Not measured: 2", "state=unmeasured", ["backup-nas", "intranet"]],
      ["Certificates due: 3", "state=certificate", ["portal", "docs", "mail"]],
    ] as const) {
      await user.click(screen.getByRole("link", { name: tile }))
      expect([search(), await names()]).toEqual([asks, left])
    }
    await user.click(within(screen.getByRole("list", { name: "Notices" })).getByRole("link", { name: "1 monitor" }))
    expect([search(), await names()]).toEqual(["place=h-web-2", ["backup-nas"]])

    await user.type(screen.getByRole("textbox", { name: "Find a monitor" }), "zzz")
    expect(await screen.findByText("No monitor matches")).toBeTruthy()
    expect(search()).toBe("q=zzz&place=h-web-2")
    await user.click(screen.getByRole("button", { name: "Clear" }))
    expect([search(), (await names()).length, focusedName()]).toEqual(["", 14, "Find a monitor"])
  })

  test("with a host chosen offer to pause and to resume what they leave, and no other", async () => {
    const plans: unknown[] = []
    show({
      search: "?host=h-web-1&q=example",
      routes: Object.fromEntries(
        ["monitors.monitor.pause", "monitors.monitor.resume"].map((name): [string, StubHandler] => [
          action(name, "plan"),
          ({ body }) => {
            plans.push(body)
            return { body: makePlan(name) }
          },
        ]),
      ),
    })
    expect(await names()).toEqual(["blog", "wiki", "api", "docs", "shop", "legacy"])
    const user = userEvent.setup()
    const ids = ["m-blog", "m-wiki", "m-api", "m-docs", "m-shop", "m-legacy"]
    await user.click(screen.getByRole("button", { name: "Resume these 6" }))
    expect(await screen.findByRole("dialog", { name: "Resume 6 monitors" })).toBeTruthy()
    await waitFor(() => expect(plans).toEqual([{ input: { ids } }]))
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())

    const pause = screen.getByRole("button", { name: "Pause these 6" })
    await user.click(pause)
    const form = await screen.findByRole("dialog", { name: "Pause 6 monitors" })
    expect(within(form).getAllByRole("radio").map((r) => [document.querySelector(`label[for="${r.id}"]`)!.textContent, r.getAttribute("aria-checked")])).toEqual([
      ["Until I resume it", "true"], ["1 hour", "false"], ["4 hours", "false"], ["1 day", "false"], ["7 days", "false"],
    ])
    expect(document.activeElement).toBe(within(form).getByRole("radio", { name: "Until I resume it" }))
    await user.click(within(form).getByRole("radio", { name: "4 hours" }))
    await user.click(within(form).getByRole("button", { name: "Review change" }))
    await waitFor(() => expect(plans[1]).toEqual({ input: { ids, minutes: 240 } }))
    // Leaving the review leads back to the form, and leaving that to the button.
    await user.keyboard("{Escape}")
    await waitFor(() => expect(focusedName()).toBe("Review change"))
    await discardForm(user)
    await waitFor(() => expect([screen.queryByRole("dialog"), document.activeElement === pause]).toEqual([null, true]))
  })
})

describe("a button that goes hands its focus on", () => {
  const paused: MonitorList = { ...fx.lists.default, monitors: fx.lists.default.monitors.map((m) => ({ ...m, state: "paused" })) }
  test.each<[string, string, MonitorList, MonitorList, () => HTMLElement]>([
    ["Pause these 3", "?host=h-web-1&state=up", fx.lists.default, paused, () => screen.getByRole("region", { name: "Monitor list" })],
    ["Enable monitors on web-2", "", fx.lists.problems, fx.lists.default, () => screen.getByRole("heading", { level: 1 })],
    ["Add monitor", "", fx.lists.empty, fx.lists.default, () => screen.getByRole("button", { name: "Add monitor" })],
  ])("%s", async (name, search, before, after, holder) => {
    let list = before
    const { client } = show({ search, routes: { [action("monitors.monitor.list")]: () => ok(list) } })
    if (before.monitors.length === 0) await screen.findByText("No monitors yet")
    const button = await screen.findByRole("button", { name })
    button.focus()
    list = after
    await act(() => client.invalidateQueries({ queryKey: MONITORS_QUERY_KEY }))
    await waitFor(() => expect([button.isConnected, document.activeElement === holder()]).toEqual([false, true]))
  })
})

describe("what the page says", () => {
  test("of a place that has just gone offline agrees with its rows", async () => {
    show({ list: fx.lists.problems })
    const notices = within(await screen.findByRole("list", { name: "Notices" })).getAllByRole("listitem")
    expect(notices.map((n) => n.textContent)).toEqual([
      `web-1 is offline since ${formatClock("2026-12-22T14:31:00Z")}. Its 5 monitors show their last result.Open web-1`,
      "The monitors module is off on web-2. 4 monitors are not measured.Enable",
      "edge-1 reaches no address on the internet. 3 monitors are not measured.Open edge-1",
      "and 3 more hosts",
    ])
    const states = async (place: string) => (await rows()).filter((r) => r.cells[5]!.textContent === place).map((r) => r.cells[1]!.textContent)
    expect(await states("web-1")).toEqual(Array.from({ length: 5 }, () => "Up"))
    expect(await states("web-2")).toEqual(Array.from({ length: 4 }, () => "Not measuredThe monitors module is off on web-2"))
  })

  test("of the channels tells apart what reaches nobody", async () => {
    show({ list: fx.lists.criticalOnly })
    const notices = within(await screen.findByRole("list", { name: "Notices" })).getAllByRole("listitem")
    expect(notices.map((n) => n.textContent)).toEqual([
      "No channel takes the alerts of 1 monitor.Notifications",
      "No channel takes the certificate warnings of 2 monitors.Notifications",
    ])
  })

  test("of a monitor that is an hour old names the time its uptime counts from", async () => {
    show()
    expect((await rowOf("docs")).cells[2]!.textContent).toBe(`100 %since ${formatClock("2026-12-22T13:33:00Z")}`)
    expect((await rowOf("shop")).cells[2]!.textContent).toBe("99.98 %")
    expect((await rowOf("backup-nas")).cells[2]!.textContent).toBe("100 %62 % measured")
  })

  test("after a failed refresh stands above the rows that were read", async () => {
    let answer: StubResponse = ok(fx.lists.default)
    const { client } = show({ routes: { [action("monitors.monitor.list")]: () => answer } })
    expect(await names()).toHaveLength(14)
    answer = refused(503, "unavailable", "The controller is busy; try again")
    await act(() => client.invalidateQueries({ queryKey: MONITORS_QUERY_KEY }))
    const text = await screen.findByText("Couldn't load the monitors: The controller is busy; try again")
    expect(await names()).toHaveLength(14)
    expect(text.compareDocumentPosition(await table()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })
})
