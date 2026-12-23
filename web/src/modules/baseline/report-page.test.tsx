import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { Route, Routes } from "react-router"
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest"
import * as fx from "@/modules/baseline-fixtures"
import { makeChange, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { isAccepted } from "./baseline"
import BaselineRoutes from "./routes"
import type { Check, Finding, Report } from "./types"

const ACTIONS = "POST /api/v1/actions"
const PAGE = "/hosts/h1/baseline"
const PASSWORD = "2 accounts can sign in over SSH with a password"
const ok = (output: unknown): StubResponse => ({ body: { output } })
const refusal = (code: string, detail: string): StubResponse => ({ status: 409, body: { type: "about:blank", title: detail, status: 409, detail, code } })

// decision plans and applies action, which ends completed; host answers it from then on.
function decision(action: string, onApply: () => void): Record<string, StubHandler> {
  const change = makeChange(action, null, { id: `c-${action}`, class: "compensable", state: "completed" })
  return {
    [`${ACTIONS}/${action}/v1/plan`]: { body: makePlan(action) },
    [`${ACTIONS}/${action}/v1/apply`]: () => {
      onApply()
      return { body: change }
    },
    [`GET /api/v1/changes/${change.id}`]: { body: change },
  }
}

// setup shows the tab of a host whose reads answer host.report, unless the
// controller is down.
function setup(report: Report, { path = PAGE, routes = {} }: { path?: string; routes?: Record<string, StubHandler> } = {}) {
  const host = { report, down: false }
  const calls = stubFetch({ [`${ACTIONS}/baseline.report.get/v1/read`]: () => (host.down ? { ...refusal("unavailable", "busy"), status: 503 } : ok(host.report)), ...routes })
  renderWithProviders(
    <>
      <Routes>
        <Route path="/hosts/:hostId/baseline/*" element={<BaselineRoutes hostId="h1" />} />
      </Routes>
      <Toaster />
    </>,
    { path },
  )
  const sent = (action: string) => calls.filter((c) => c.path === `/api/v1/actions/${action}`).map((c) => (c.body as { input: unknown }).input)
  return { host, sent, user: userEvent.setup({ advanceTimers: (ms) => vi.advanceTimersByTime(ms) }) }
}

// edited is report with one check as over says.
const edited = (report: Report, id: string, over: (check: Check) => Partial<Check>): Report => ({ ...report, checks: report.checks.map((c) => (c.id === id ? { ...c, ...over(c) } : c)) })
const decided = (acceptance: Finding["acceptance"]) => (check: Check) => ({ findings: check.findings.map((f) => ({ ...f, acceptance })) })

const toasts = () => [...document.querySelectorAll(".dr-toast-title")].map((t) => t.textContent)
const told = (title: string) => waitFor(() => expect(toasts()).toContain(title))
const button = (name: string) => screen.findByRole("button", { name })
const dialogs = () => screen.queryAllByRole("dialog").length
const seconds = (n: number) => act(() => vi.advanceTimersByTimeAsync(n * 1000))

beforeEach(() => void vi.useFakeTimers({ shouldAdvanceTime: true, now: Date.parse(fx.baselineNow) }))
afterEach(() => {
  act(() => void toast.dismiss())
  vi.useRealTimers()
})

describe("Check now", () => {
  const CHECK = `${ACTIONS}/baseline.report.check/v1/read`
  const started = { [CHECK]: ok({ state: "started" }) }

  test("follows the check to its end and says what it changed", async () => {
    const { host, user, sent } = setup(fx.reportDefault, { routes: started })
    host.report = { ...fx.reportDefault, checking: "waiting" }
    await user.click(await button("Check now"))
    expect(await screen.findByText("Waiting for other hosts")).toBeTruthy()
    host.report = { ...fx.reportDefault, checking: "running" }
    await seconds(2)
    expect(await screen.findByText("Checking, up to 4 min")).toBeTruthy()

    // Accepted while the check runs: that is not repaired.
    const accepted = edited(host.report, "ssh.password", decided({ value: "", reason: "Office only", until: "", by: "mia", at: "", ended: "", endedAt: "" }))
    host.report = accepted
    await seconds(2)
    expect(toasts()).toEqual([])
    const none = () => ({ findings: [], outcome: "passed" as const })
    const another = (c: Check) => ({ findings: [...c.findings, { ...c.findings[0]!, object: "interface:eth1" }] })
    host.report = { ...edited(edited(edited(accepted, "kernel.ptrace", none), "updates.reboot", none), "net.rp-filter", another), checking: "", checkedAt: new Date().toISOString() }
    await seconds(2)
    await told("Check finished")
    expect(screen.getByText("1 new finding, 2 fixed")).toBeTruthy()
    expect(screen.getByText("Checked just now")).toBeTruthy()
    expect(document.activeElement).toBe(await button("Check now"))
    expect(sent("baseline.report.check/v1/read")).toEqual([{ hostId: "h1" }])
    // An ordinary read tells nothing; the toast is gone by then.
    host.report = fx.reportClean
    await seconds(61)
    expect([toasts(), screen.getByRole("tab", { name: "Open (0)" })]).toEqual([[], expect.anything()])
  })

  test.each<[string, Report["failed"]]>([
    ["the first time", null],
    ["again", { ...fx.reportFailed.failed!, at: fx.reportDefault.checkedAt }],
  ])("a check that fails %s leaves the notice of the page to say so", async (_, failed) => {
    const { host, user } = setup({ ...fx.reportDefault, failed }, { routes: started })
    await button("Check now")
    host.report = { ...fx.reportDefault, failed: fx.reportFailed.failed }
    await user.click(await button("Check now"))
    expect(await screen.findByText(/^The last check failed 2 min ago/)).toBeTruthy()
    await seconds(4)
    expect(toasts()).toEqual([])
  })

  // Nothing is stored of a check that the end of the controller cuts off.
  test.each<[string, Report]>([
    ["its last report", fx.reportDefault],
    ["the failure before", fx.reportFailed],
    ["no report", fx.reportNever],
  ])("a check that is cut off is not finished, and leaves the host with %s", async (_, report) => {
    const { host, user } = setup(report, { routes: started })
    await button("Check now")
    host.report = { ...report, checking: "running" }
    await user.click(await button("Check now"))
    expect(await screen.findByText("Checking, up to 4 min")).toBeTruthy()
    host.down = true
    await seconds(4)
    expect(toasts()).toEqual([])
    Object.assign(host, { report, down: false })
    await seconds(2)
    await told("The check did not finish")
    expect(screen.getByText("It was cut off, for example by a restart of Darkpanel. Press Check now again.")).toBeTruthy()
    expect(toasts()).toEqual(["The check did not finish"])
    expect((await button("Check now")).getAttribute("aria-busy")).toBe("false")
  })

  test("a host that is revoked while it is checked says so itself", async () => {
    const { host, user } = setup(fx.reportDefault, { routes: started })
    await button("Check now")
    host.report = { ...fx.reportDefault, checking: "running" }
    await user.click(await button("Check now"))
    host.report = { ...fx.reportDefault, state: "revoked" }
    await seconds(2)
    expect(await screen.findByText("This host is revoked. It is not checked any more.")).toBeTruthy()
    expect(toasts()).toEqual([])
  })

  test.each<[string, StubResponse, title: string, text: string | null]>([
    ["one has just ended", ok({ state: "recent" }), "Checked just now", null],
    ["it is refused", refusal("baseline.not_running", "The controller is starting."), "Couldn't start the check", "The controller is starting."],
  ])("says when %s", async (_, answer, title, text) => {
    const { user } = setup(fx.reportDefault, { routes: { [CHECK]: answer } })
    await user.click(await button("Check now"))
    await told(title)
    if (text !== null) expect(screen.getByText(text)).toBeTruthy()
    expect(toasts()).toEqual([title])
    expect((await button("Check now")).getAttribute("aria-busy")).toBe("false")
  })
})

test("the chosen tab stands in the address", async () => {
  const { user } = setup(fx.reportDefault, { path: `${PAGE}?tab=accepted` })
  const address = () => screen.getByTestId("location").textContent
  expect(await screen.findByRole("table", { name: "Accepted findings" })).toBeTruthy()
  await user.click(screen.getByRole("tab", { name: "Passed (27)" }))
  expect(address()).toBe(`${PAGE}?tab=passed`)
  await user.click(screen.getByRole("tab", { name: "Open (10)" }))
  expect(address()).toBe(PAGE)
})

describe("a finding", () => {
  test("is accepted and withdrawn by the keyboard, and the focus is on its row or on the tabs", async () => {
    const { counts } = fx.reportDefault
    const accepted = { ...edited(fx.reportDefault, "ssh.password", decided({ value: "anna, deploy", reason: "Office only", until: "", by: "admin", at: fx.baselineNow, ended: "", endedAt: "" })), counts: { ...counts, high: 2, accepted: 3 } }
    const { host, user, sent } = setup(fx.reportDefault, {
      routes: {
        ...decision("baseline.finding.accept", () => (host.report = accepted)),
        ...decision("baseline.finding.reopen", () => (host.report = fx.reportDefault)),
      },
    })
    const row = await button(PASSWORD)
    act(() => row.focus())
    await user.keyboard("{Enter}")
    expect(document.activeElement).toBe(screen.getByRole("heading", { level: 2, name: PASSWORD }))
    await user.keyboard("{Escape}")
    expect([dialogs(), document.activeElement]).toEqual([0, row])

    await user.keyboard("{Enter}")
    await user.click(await button("Accept…"))
    await user.click(await button("Review change"))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Reason")))
    expect(screen.getByText("Say why this is fine here")).toBeTruthy()
    await user.keyboard("Office only")
    await user.click(await button("Review change"))
    await user.click(await button("Apply"))
    await told("Finding accepted")
    await screen.findByTestId("change-done")
    await user.keyboard("{Escape}")
    expect(dialogs()).toBe(0)
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("tab", { name: "Open (9)" })))
    const { fingerprint } = fx.reportDefault.checks.find((c) => c.id === "ssh.password")!.findings[0]!
    expect(sent("baseline.finding.accept/v1/plan")).toEqual([{ hostId: "h1", check: "ssh.password", object: "", reason: "Office only", until: "", fingerprint, severity: "high" }])

    await user.click(screen.getByRole("tab", { name: "Accepted (3)" }))
    await user.click(await button(PASSWORD))
    await user.click(await button("Withdraw"))
    await user.click(await button("Apply"))
    await told("Acceptance withdrawn")
    await screen.findByTestId("change-done")
    await user.keyboard("{Escape}")
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("tab", { name: "Accepted (2)" })))
    expect(sent("baseline.finding.reopen/v1/plan")).toEqual([{ hostId: "h1", check: "ssh.password", object: "" }])
  })

  test("that changed since the form opened is shown again before it can be accepted", async () => {
    const text = "The finding has changed since you opened it. Look at it again before you accept it."
    const PLAN = `${ACTIONS}/baseline.finding.accept/v1/plan`
    const { host, user, sent } = setup(fx.reportDefault, {
      routes: { [PLAN]: (call) => ((call.body as { input: Finding }).input.fingerprint === "new" ? { body: makePlan("baseline.finding.accept") } : refusal("baseline.finding_changed", text)) },
    })
    await user.click(await button(PASSWORD))
    await user.click(await button("Accept…"))
    // The page learns of it by itself, the form does not follow.
    host.report = edited(fx.reportDefault, "ssh.password", (c) => ({ findings: c.findings.map((f) => ({ ...f, value: "anna, deploy, olga", fingerprint: "new" })) }))
    await seconds(61)
    const form = within(screen.getByRole("dialog", { name: "Accept this finding" }))
    expect(form.getByText("anna, deploy")).toBeTruthy()
    await user.type(form.getByLabelText("Reason"), "Office only")
    await user.click(await button("Review change"))
    expect((await form.findByRole("alert")).textContent).toBe(text)
    expect(await form.findByText("anna, deploy, olga")).toBeTruthy()
    await user.click(await button("Review change"))
    expect(await button("Apply")).toBeTruthy()
    expect(sent("baseline.finding.accept/v1/plan").map((input) => (input as Finding).fingerprint)).toEqual([expect.not.stringMatching("new"), "new"])
  })

  test("is not reviewed with a reason that was changed while the plan was made", async () => {
    let answer: (r: StubResponse) => void = () => {}
    const { user } = setup(fx.reportDefault, { routes: { [`${ACTIONS}/baseline.finding.accept/v1/plan`]: () => new Promise<StubResponse>((resolve) => (answer = resolve)) } })
    await user.click(await button(PASSWORD))
    await user.click(await button("Accept…"))
    await user.type(screen.getByLabelText("Reason"), "Office only")
    await user.click(await button("Review change"))
    const send = await screen.findByRole("button", { name: "Review change", busy: true })
    await user.type(screen.getByLabelText("Reason"), " until May")
    expect(send.getAttribute("aria-busy")).toBe("false")
    await act(async () => answer({ body: makePlan("baseline.finding.accept") }))
    expect(screen.queryByRole("button", { name: "Apply" })).toBeNull()
  })

  test("that the next check does not find closes its sheet", async () => {
    const { host, user } = setup(fx.reportDefault)
    await user.click(await button(PASSWORD))
    host.report = fx.reportClean
    await seconds(61)
    await waitFor(() => expect(dialogs()).toBe(0))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("tab", { name: "Open (0)" })))
    host.report = fx.reportDefault
    await seconds(61)
    expect(await button(PASSWORD)).toBeTruthy()
    expect(dialogs()).toBe(0)
  })
})

test("the fixtures hold what these tests change", () => {
  const open = fx.reportDefault.checks.flatMap((c) => c.findings.filter((f) => !isAccepted(f)).map(() => c.id))
  for (const id of ["ssh.password", "kernel.ptrace", "updates.reboot", "net.rp-filter"]) expect(open.filter((c) => c === id)).toEqual([id])
})
