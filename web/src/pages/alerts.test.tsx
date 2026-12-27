import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"
import type { AlertRule, FiredAlert, HostGroup } from "@/api/types"
import { ALERT_RULES_QUERY_KEY, ALERTS_QUERY_KEY, MONITOR_ALERTS_QUERY_KEY } from "@/lib/alerts"
import { valueText } from "@/lib/alerts"
import { formatTime } from "@/lib/format"
import * as fx from "@/modules/monitors/fixtures"
import { makeChange, makePlan, memberSession, renderWithProviders, stubFetch, type StubResponse } from "@/test/utils"
import { AlertsPage } from "./alerts"

const route = (action: string, op: string) => `POST /api/v1/actions/${action}/v1/${op}`

function alert(over: Partial<FiredAlert>): FiredAlert {
  return { ruleId: "r1", ruleName: "Disk almost full", metric: "disk", severity: "warning", hostId: "h1", hostName: "web-2", subject: "/", state: "firing", since: "2026-11-24T08:51:00Z", value: 93.4, ...over }
}

function rule(over: Partial<AlertRule>): AlertRule {
  return {
    id: "r1", name: "Disk almost full", metric: "disk", comparator: ">", threshold: 90, durationMin: 10, severity: "warning", target: "*", targetName: "", enabled: true,
    createdAt: "2026-11-20T08:00:00Z", updatedAt: "2026-11-20T08:00:00Z", ...over,
  }
}

const groups: HostGroup[] = [{ id: "g1", name: "web", hostIds: [], hostCount: 0, grantCount: 0, createdAt: "2026-11-20T08:00:00Z" }]

const alerts = [
  alert({ ruleId: "r9", ruleName: "Disk almost full", state: "resolved", hostId: "h3", hostName: "web-3", subject: "/srv", since: "2026-11-24T07:00:00Z", value: 91.2 }),
  alert({ ruleId: "r2", ruleName: "Host offline", metric: "offline", severity: "critical", hostId: "h2", hostName: "db-1", subject: "", since: "2026-11-24T09:28:00Z", value: 12 }),
  alert({}),
]

const rules = [
  rule({ id: "r2", name: "Host offline", metric: "offline", durationMin: 5, severity: "critical" }),
  rule({ id: "r1" }),
  rule({ id: "r3", name: "Busy CPU", metric: "cpu", threshold: 85, durationMin: 15, target: "g1", targetName: "web", enabled: false }),
  rule({ id: "r4", name: "Idle load", metric: "load", comparator: "<", threshold: 0.5, durationMin: 1 }),
]

function stub(extra: Parameters<typeof stubFetch>[0] = {}) {
  return stubFetch({
    [route("metrics.alert.list", "read")]: { body: { output: { alerts } } },
    [route("monitors.alert.list", "read")]: { body: { output: { alerts: [] } } },
    [route("metrics.alert.list-rules", "read")]: { body: { output: { rules } } },
    [route("core.group.list", "read")]: { body: { output: { groups } } },
    ...extra,
  })
}

afterEach(() => vi.useRealTimers())

const rows = (table: HTMLElement) => within(table).getAllByRole("row").slice(1)

test("UI-5 firing alerts come first with severity as text and icon, host, alert, value and since", async () => {
  stub()
  renderWithProviders(<AlertsPage />)
  const firing = await screen.findByRole("table", { name: "Firing alerts" })
  const resolved = screen.getByRole("table", { name: "Resolved alerts" })
  expect(firing.compareDocumentPosition(resolved) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  const [offline, disk] = rows(firing)
  expect(rows(firing)).toHaveLength(2)
  expect(within(offline!).getByText("Critical")).toBeTruthy()
  expect(within(offline!).getByRole("link", { name: "db-1" }).getAttribute("href")).toBe("/hosts/h2")
  expect(within(offline!).getByText("Host offline")).toBeTruthy()
  expect(within(offline!).getByText("No connection for 12 minutes")).toBeTruthy()
  expect(within(disk!).getByText("Warning")).toBeTruthy()
  expect(within(disk!).getByText("Disk almost full on /")).toBeTruthy()
  expect(within(disk!).getByText("93.4 %")).toBeTruthy()
  expect(within(disk!).getAllByRole("cell")[4]!.textContent).toBe(formatTime("2026-11-24T08:51:00Z"))
  expect(within(offline!).getAllByRole("cell")[4]!.textContent).toBe(formatTime("2026-11-24T09:28:00Z"))
  expect(within(resolved).getByText("Disk almost full on /srv")).toBeTruthy()

  const table = screen.getByRole("table", { name: "Alert rules" })
  const [off, full, cpu, load] = rows(table)
  expect(within(off!).getByText("Offline")).toBeTruthy()
  expect(within(off!).getByText("5 minutes")).toBeTruthy()
  expect(within(full!).getByText("Disk above 90 %")).toBeTruthy()
  expect(within(full!).getByText("All hosts")).toBeTruthy()
  expect(within(cpu!).getByText("Group web")).toBeTruthy()
  expect(within(cpu!).getByText("Off")).toBeTruthy()
  expect(within(cpu!).getByRole("switch", { name: "Busy CPU enabled" }).getAttribute("aria-checked")).toBe("false")
  expect(within(load!).getByText("Load below 0.5 per CPU")).toBeTruthy()
  expect(within(load!).getByText("1 minute")).toBeTruthy()
})

test("a resolved offline alert says how long the host was away, or nothing of it where that was not kept", () => {
  const offline = (state: "firing" | "resolved", value: number) => valueText({ metric: "offline", state, value })
  expect(offline("firing", 5)).toBe("No connection for 5 minutes")
  expect(offline("resolved", 12)).toBe("Offline for 12 minutes")
  expect(offline("resolved", 200)).toBe("Offline for 3 h 20 min")
  expect(offline("resolved", 0)).toBe("Connected again")
})

test("no firing alert says so, and no rule shows the empty state", async () => {
  stubFetch({
    [route("metrics.alert.list", "read")]: { body: { output: { alerts: [] } } },
    [route("monitors.alert.list", "read")]: { body: { output: { alerts: [] } } },
    [route("metrics.alert.list-rules", "read")]: { body: { output: { rules: [] } } },
  })
  renderWithProviders(<AlertsPage />)
  expect(await screen.findByText("No alerts firing")).toBeTruthy()
  expect(await screen.findByText("No alert rules")).toBeTruthy()
  expect(screen.queryByRole("heading", { name: "Resolved in the last 24 hours" })).toBeNull()
})

test("rules whose alerts no channel takes are counted, with the way to the channels", async () => {
  const channel = { id: "c1", kind: "ntfy", name: "phone", minSeverity: "warning", kinds: [], groupIds: [], enabled: true, createdAt: "2026-11-20T08:00:00Z", lastDelivery: null }
  for (const [channels, text] of [
    [[], "No channel takes the alerts of 3 rules; this page alone shows them. Notifications"],
    [[{ ...channel, enabled: false }, { ...channel, kinds: ["change.failed"] }], "No channel takes the alerts of 3 rules; this page alone shows them. Notifications"],
    [[{ ...channel, minSeverity: "critical", groupIds: ["g1"] }], "No channel takes the alerts of 2 rules; this page alone shows them. Notifications"],
    [[channel], null],
  ] as const) {
    stub({ [route("notify.channel.list", "read")]: { body: { output: { channels } } } })
    const { unmount } = renderWithProviders(<AlertsPage />)
    await screen.findByRole("table", { name: "Alert rules" })
    const link = screen.queryByRole("link", { name: "Notifications" })
    expect(link?.parentElement?.textContent ?? null).toBe(text)
    if (text !== null) expect(link?.getAttribute("href")).toBe("/settings/notifications")
    unmount()
  }
})

test("a read that fails says so and keeps the alerts, the rules and the focus", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let down = false
  const busy = { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the controller is busy", code: "unavailable" } }
  stub({
    [route("metrics.alert.list", "read")]: () => (down ? busy : { body: { output: { alerts } } }),
    [route("metrics.alert.list-rules", "read")]: () => (down ? busy : { body: { output: { rules } } }),
  })
  const { client } = renderWithProviders(<AlertsPage />)
  const link = within(await screen.findByRole("table", { name: "Firing alerts" })).getByRole("link", { name: "db-1" })
  await screen.findByRole("table", { name: "Alert rules" })
  link.focus()
  down = true
  await act(() => vi.advanceTimersByTimeAsync(60_000))
  expect((await screen.findByRole("alert")).textContent).toContain("Couldn't load alerts: the controller is busy")
  // Every change of a rule reads the rules again.
  await act(() => client.invalidateQueries({ queryKey: ALERT_RULES_QUERY_KEY }))
  expect(await screen.findByText("Couldn't load alert rules: the controller is busy")).toBeTruthy()
  expect(document.activeElement).toBe(link)
  expect(screen.getByRole("switch", { name: "Host offline enabled" })).toBeTruthy()
  down = false
  await act(() => vi.advanceTimersByTimeAsync(60_000))
  await act(() => client.invalidateQueries({ queryKey: ALERT_RULES_QUERY_KEY }))
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull())
})

test("alerts that were never read keep the rules and the focus on Retry through each poll", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  const waiting: ((r: StubResponse) => void)[] = []
  const busy = { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the controller is busy", code: "unavailable" } }
  stub({ [route("metrics.alert.list", "read")]: () => new Promise((resolve) => waiting.push(resolve)) })
  renderWithProviders(<AlertsPage />)
  const answer = async (r: StubResponse) => {
    await waitFor(() => expect(waiting).toHaveLength(1))
    await act(async () => waiting.pop()!(r))
  }
  expect(await screen.findByRole("status", { name: "Loading the alerts" })).toBeTruthy()
  expect(screen.queryByRole("heading", { name: "Rules" })).toBeNull()
  await answer(busy)
  expect(await screen.findByText("Couldn't load alerts: the controller is busy")).toBeTruthy()
  const held = [await screen.findByRole("switch", { name: "Host offline enabled" }), screen.getByRole("button", { name: "Retry" })]
  for (const element of held) {
    element.focus()
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    await waitFor(() => expect(waiting).toHaveLength(1))
    expect([held.map((h) => h.isConnected), document.activeElement === element]).toEqual([[true, true], true])
    await answer(busy)
    expect([held.map((h) => h.isConnected), document.activeElement === element]).toEqual([[true, true], true])
  }
  await act(() => vi.advanceTimersByTimeAsync(60_000))
  await answer({ body: { output: { alerts } } })
  expect(await screen.findByRole("table", { name: "Firing alerts" })).toBeTruthy()
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("heading", { level: 1, name: "Alerts" })))
})

test("UX-5 the rule's switch applies through the change dialog", async () => {
  const calls = stub({
    [route("metrics.alert.update", "plan")]: { body: makePlan("metrics.alert.update", { confirmation: null }) },
    [route("metrics.alert.update", "apply")]: { body: makeChange("metrics.alert.update", rules[0]) },
  })
  renderWithProviders(<AlertsPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("switch", { name: "Host offline enabled" }))
  const change = await screen.findByRole("dialog", { name: "Turn off Host offline" })
  await user.click(await within(change).findByRole("button", { name: "Apply" }))
  expect(calls.find((c) => c.path.endsWith("metrics.alert.update/v1/plan"))?.body).toEqual({
    input: { id: "r2", name: "Host offline", metric: "offline", durationMin: 5, severity: "critical", target: "*", enabled: false },
  })
  await waitFor(() => expect(calls.filter((c) => c.path.endsWith("metrics.alert.list-rules/v1/read")).length).toBeGreaterThan(1))
})

test("UX-5 New rule checks its fields inline, then plans the rule", async () => {
  const calls = stub({
    [route("metrics.alert.create", "plan")]: { body: makePlan("metrics.alert.create", { confirmation: null }) },
  })
  renderWithProviders(<AlertsPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "New rule" }))
  const form = await screen.findByRole("dialog", { name: "New rule" })
  await user.click(within(form).getByRole("radio", { name: "CPU" }))
  await user.clear(within(form).getByLabelText("Above (%)"))
  await user.type(within(form).getByLabelText("Above (%)"), "120")
  await user.clear(within(form).getByLabelText("For (minutes)"))
  await user.type(within(form).getByLabelText("For (minutes)"), "1441")
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  expect(within(form).getByText("Enter 0 to 100.")).toBeTruthy()
  expect(within(form).getByText("Enter whole minutes from 1 to 1440.")).toBeTruthy()
  expect(within(form).getByText("Enter a name")).toBeTruthy()
  expect(within(form).getByLabelText("For (minutes)").getAttribute("aria-invalid")).toBe("true")
  expect(calls.some((c) => c.path.includes("metrics.alert.create"))).toBe(false)

  await user.type(within(form).getByLabelText("Name"), "Busy CPU")
  await user.click(within(form).getByRole("radio", { name: "Below" }))
  await user.clear(within(form).getByLabelText("Below (%)"))
  await user.type(within(form).getByLabelText("Below (%)"), "12.5")
  await user.clear(within(form).getByLabelText("For (minutes)"))
  await user.type(within(form).getByLabelText("For (minutes)"), "1440")
  await user.click(within(form).getByRole("radio", { name: "Critical" }))
  await user.click(within(form).getByLabelText("Hosts"))
  await user.click(await screen.findByRole("option", { name: "Group web" }))
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  expect(await screen.findByRole("dialog", { name: "Create the rule Busy CPU" })).toBeTruthy()
  await waitFor(() =>
    expect(calls.find((c) => c.path.endsWith("metrics.alert.create/v1/plan"))?.body).toEqual({
      input: { name: "Busy CPU", metric: "cpu", comparator: "<", threshold: 12.5, durationMin: 1440, severity: "critical", target: "g1" },
    }),
  )
})

test("an offline rule sends no threshold, and load allows up to 1000", async () => {
  const calls = stub({ [route("metrics.alert.create", "plan")]: { body: makePlan("metrics.alert.create", { confirmation: null }) } })
  renderWithProviders(<AlertsPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "New rule" }))
  const form = await screen.findByRole("dialog", { name: "New rule" })
  await user.click(within(form).getByRole("radio", { name: "Load" }))
  await user.clear(within(form).getByLabelText("Above (per CPU)"))
  await user.type(within(form).getByLabelText("Above (per CPU)"), "1001")
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  expect(within(form).getByText("Enter 0 to 1000.")).toBeTruthy()
  await user.type(within(form).getByLabelText("Name"), "Down")
  await user.click(within(form).getByRole("radio", { name: "Offline" }))
  expect(within(form).queryByLabelText(/^Above/)).toBeNull()
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  await waitFor(() =>
    expect(calls.find((c) => c.path.endsWith("metrics.alert.create/v1/plan"))?.body).toEqual({
      input: { name: "Down", metric: "offline", durationMin: 10, severity: "warning", target: "*" },
    }),
  )
})

test("editing a rule keeps its id and enabled state", async () => {
  const calls = stub({ [route("metrics.alert.update", "plan")]: { body: makePlan("metrics.alert.update", { confirmation: null }) } })
  renderWithProviders(<AlertsPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Actions for Busy CPU" }))
  await user.click(await screen.findByRole("menuitem", { name: "Edit" }))
  const form = await screen.findByRole("dialog", { name: "Edit Busy CPU" })
  expect((within(form).getByLabelText("Above (%)") as HTMLInputElement).value).toBe("85")
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  await waitFor(() =>
    expect(calls.find((c) => c.path.endsWith("metrics.alert.update/v1/plan"))?.body).toEqual({
      input: { id: "r3", name: "Busy CPU", metric: "cpu", durationMin: 15, severity: "warning", target: "g1", comparator: ">", threshold: 85, enabled: false },
    }),
  )
})

test("UX-8 a member sees the firing alerts of its hosts and no rule controls", async () => {
  const calls = stub()
  renderWithProviders(<AlertsPage />, { session: memberSession(), hostScope: "read" })
  expect(await screen.findByRole("table", { name: "Firing alerts" })).toBeTruthy()
  expect(screen.queryByRole("button", { name: "New rule" })).toBeNull()
  expect(screen.queryByRole("heading", { name: "Rules" })).toBeNull()
  expect(screen.queryByRole("switch")).toBeNull()
  expect(calls.some((c) => c.path.includes("metrics.alert.list-rules"))).toBe(false)
})

test("a failed load says so and retries", async () => {
  let fail = true
  stubFetch({
    [route("metrics.alert.list", "read")]: () =>
      fail ? { status: 500, body: { type: "about:blank", title: "x", status: 500, detail: "boom", code: "internal" } } : { body: { output: { alerts } } },
    [route("monitors.alert.list", "read")]: { body: { output: { alerts: [] } } },
    [route("metrics.alert.list-rules", "read")]: { body: { output: { rules } } },
  })
  renderWithProviders(<AlertsPage />)
  expect(await screen.findByText("Couldn't load alerts: boom")).toBeTruthy()
  fail = false
  await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }))
  expect(await screen.findByRole("table", { name: "Firing alerts" })).toBeTruthy()
})

const busy: StubResponse = { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the controller is busy", code: "unavailable" } }

test("the alerts of rules and of monitors stand in one table, the newest first, and lead to what they are about", async () => {
  const rule = alert({ hostId: "h-db-1", hostName: "db-1", since: "2026-12-22T14:10:00Z" })
  stub({ [route("metrics.alert.list", "read")]: { body: { output: { alerts: [rule] } } }, [route("monitors.alert.list", "read")]: { body: { output: fx.alerts.default } } })
  renderWithProviders(<AlertsPage />)
  const cells = (row: HTMLElement) => within(row).getAllByRole("cell").slice(0, 4).map((c) => c.textContent)
  const link = (row: HTMLElement) => within(within(row).getAllByRole("cell")[2]!).queryByRole("link")?.getAttribute("href")
  const firing = rows(await screen.findByRole("table", { name: "Firing alerts" }))
  expect(firing.map((r) => [...cells(r), link(r)])).toEqual([
    ["Critical", "edge-1", "edge-1 reaches no address on the internet3 monitors", "Its internet connection is the likely cause", "/monitors?place=h-edge-1"],
    ["Warning", "db-1", "Disk almost full on /", "93.4 %", undefined],
    ["Critical", "web-1", "wiki is down", "The server answered 503", "/monitors/m-wiki"],
    ["Warning", "web-2", "Monitors checked from web-2 get no result", "The monitors module is off on web-2", "/hosts/h-web-2"],
    ["Critical", "—", "portal has no valid certificate", "The certificate has expired", "/monitors/m-portal"],
    ["Warning", "—", "The certificate of mail ends in 13 days", "Valid until 2027-01-04 14:33 UTC", "/monitors/m-mail"],
    ["Critical", "—", "Monitors have no host that checks them1 monitor", "Each has lost the host that checked it", "/monitors?place=deleted"],
  ])
  expect(rows(screen.getByRole("table", { name: "Resolved alerts" })).map((r) => cells(r)[2])).toEqual(["shop is up again", "The certificate of docs was renewed"])
})

test.each([
  ["metrics.alert.list", ALERTS_QUERY_KEY, "Couldn't load alerts: the controller is busy", "wiki is down"],
  ["monitors.alert.list", MONITOR_ALERTS_QUERY_KEY, "Couldn't load the alerts of monitors: the controller is busy", "No connection for 12 minutes"],
])("when %s fails, the alerts of the other read stay below its error", async (failing, key, text, other) => {
  let down = true
  const outputs: Record<string, unknown> = { "metrics.alert.list": { alerts }, "monitors.alert.list": fx.alerts.default }
  const answer = (name: string) => () => (down && name === failing ? busy : { body: { output: outputs[name] } })
  stub(Object.fromEntries(Object.keys(outputs).map((name) => [route(name, "read"), answer(name)])))
  const { client } = renderWithProviders(<AlertsPage />)
  const row = await screen.findByText(other)
  expect(screen.getByRole("alert").compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  expect(screen.getByText(text)).toBeTruthy()
  // One read alone does not tell that nothing fires.
  outputs["metrics.alert.list"] = { alerts: [] }
  outputs["monitors.alert.list"] = fx.alerts.none
  await act(() => client.invalidateQueries())
  await waitFor(() => expect(screen.queryByRole("table", { name: "Firing alerts" })).toBeNull())
  expect(screen.queryByText("No alerts firing")).toBeNull()
  down = false
  await act(() => client.invalidateQueries({ queryKey: key }))
  expect(await screen.findByText("No alerts firing")).toBeTruthy()
})

test.each<[string, StubResponse]>([
  ["is empty", { body: { output: { hosts: [] } } }],
  ["is refused", { status: 403, body: { type: "about:blank", title: "Refused", status: 403, detail: "this needs a grant", code: "auth.forbidden" } }],
])("a member whose host list %s reads why, and no alert is asked for", async (_, answer) => {
  const calls = stub({ [route("core.host.list", "read")]: answer })
  renderWithProviders(<AlertsPage />, { session: memberSession(), hostScope: "" })
  expect(await screen.findByText("No hosts yet")).toBeTruthy()
  expect(screen.getByText("An admin can give you access to hosts.")).toBeTruthy()
  expect(calls.filter((c) => c.path.includes("alert"))).toEqual([])
})
