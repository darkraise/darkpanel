import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"
import { axe } from "vitest-axe"
import type { Change, Guard, Plan, Step } from "@/api/types"
import { renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { ChangeDialog, type ChangeDialogProps } from "./change-dialog"

const PLAN = "POST /api/v1/hosts/h1/actions/cdx.rule.set/v1/plan"
const APPLY = "POST /api/v1/hosts/h1/actions/cdx.rule.set/v1/apply"
const AVAILABILITY = "GET /api/v1/hosts/h1/modules/cdx/availability"

const cdxAvailable = { module: "cdx", available: true, reason: null, actions: [{ name: "cdx.rule.set", available: true, reason: null }] }

function cdxPlan(over: Partial<Plan> = {}): Plan {
  return {
    planId: "p1", hostId: "h1", action: "cdx.rule.set", version: 1, inputHash: "h",
    diff: [{ op: "+", text: "allow 443/tcp" }, { op: " ", text: "default deny" }], guards: [],
    expiresAt: "2026-10-23T09:00:00Z", confirmation: null, ...over,
  }
}

function cdxGuard(over: Partial<Guard> = {}): Guard {
  return { id: "ssh-session", ok: false, message: "this change blocks your SSH session", overridable: true, overridden: false, ...over }
}

function cdxChange(over: Partial<Change> = {}): Change {
  return {
    id: "c1", hostId: "h1", action: "cdx.rule.set", version: 1, class: "revertible", state: "completed", actor: "user:u1",
    createdAt: "2026-10-23T08:00:00Z", updatedAt: "2026-10-23T08:00:00Z", revertDeadline: null, output: null, error: null,
    compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null, ...over,
  }
}

function cdxRender(routes: Record<string, StubHandler>, props: Partial<ChangeDialogProps> = {}) {
  const calls = stubFetch({ [AVAILABILITY]: { body: cdxAvailable }, ...routes })
  const onOpenChange = vi.fn()
  const onApplied = vi.fn()
  const result = renderWithProviders(
    <ChangeDialog
      open
      onOpenChange={onOpenChange}
      title="Allow HTTPS"
      target={{ name: "cdx.rule.set", version: 1, hostId: "h1", module: "cdx" }}
      input={{ port: 443 }}
      onApplied={onApplied}
      {...props}
    />,
  )
  return { calls, onOpenChange, onApplied, ...result }
}

afterEach(() => {
  vi.useRealTimers()
})

test("plans on open, shows the diff and applies the plan", async () => {
  const { calls, onApplied } = cdxRender({ [PLAN]: { body: cdxPlan() }, [APPLY]: { body: cdxChange() } })
  const dialog = await screen.findByRole("dialog")
  expect((await within(dialog).findByLabelText("Planned changes")).textContent).toBe("+ allow 443/tcp  default deny")
  expect(calls.find((c) => c.path.endsWith("/plan"))?.body).toEqual({ input: { port: 443 } })
  await userEvent.setup().click(within(dialog).getByRole("button", { name: "Apply" }))
  expect((await within(dialog).findByText("completed")).textContent).toBe("completed")
  expect(calls.find((c) => c.path.endsWith("/apply"))?.body).toEqual({ planId: "p1" })
  expect(onApplied).toHaveBeenCalledWith(cdxChange())
  expect(within(dialog).getByRole("link", { name: "View change" }).getAttribute("href")).toBe("/changes/c1")
})

test("a failed overridable guard can be overridden, which plans again with overrides", async () => {
  const plans: unknown[] = []
  cdxRender({
    [PLAN]: (call) => {
      plans.push(call.body)
      const overridden = plans.length > 1
      return { body: cdxPlan({ planId: `p${plans.length}`, guards: [cdxGuard({ ok: overridden, overridden })] }) }
    },
    [APPLY]: { body: cdxChange() },
  })
  const dialog = await screen.findByRole("dialog")
  const user = userEvent.setup()
  expect((await within(dialog).findByText("failed")).textContent).toBe("failed")
  expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(true)
  await user.click(within(dialog).getByRole("checkbox", { name: "Override ssh-session" }))
  expect((await within(dialog).findByText("overridden")).textContent).toBe("overridden")
  expect(plans).toEqual([{ input: { port: 443 } }, { input: { port: 443, overrides: ["ssh-session"] } }])
  await waitFor(() => expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(false))
})

test("the override checkbox stays while the replan is pending and Apply waits for its answer", async () => {
  let release: () => void = () => {}
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  let plans = 0
  cdxRender({
    [PLAN]: async () => {
      plans++
      if (plans > 1) await gate
      return { body: cdxPlan({ guards: [cdxGuard({ ok: plans > 1, overridden: plans > 1 })] }) }
    },
    [APPLY]: { body: cdxChange() },
  })
  const dialog = await screen.findByRole("dialog")
  const user = userEvent.setup()
  await user.click(await within(dialog).findByRole("checkbox", { name: "Override ssh-session" }))
  expect(within(dialog).getByRole("checkbox", { name: "Override ssh-session" })).toBeTruthy()
  expect(within(dialog).getByLabelText("Planned changes")).toBeTruthy()
  expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(true)
  release()
  await waitFor(() => expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(false))
})

test("a refused replan keeps the override checkbox so it can be unticked", async () => {
  const plans: unknown[] = []
  const problem = { type: "about:blank", title: "Locked", status: 423, detail: "lock firewall is held by change c0", code: "lock.held" }
  cdxRender({
    [PLAN]: (call) => {
      plans.push(call.body)
      if (plans.length === 2) return { status: 423, body: problem }
      return { body: cdxPlan({ guards: plans.length === 1 ? [cdxGuard({ ok: false })] : [] }) }
    },
  })
  const dialog = await screen.findByRole("dialog")
  const user = userEvent.setup()
  await user.click(await within(dialog).findByRole("checkbox", { name: "Override ssh-session" }))
  expect((await within(dialog).findByRole("alert")).textContent).toBe("lock firewall is held by change c0")
  const box = within(dialog).getByRole("checkbox", { name: "Override ssh-session" })
  expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(true)
  await user.click(box)
  await waitFor(() => expect(plans).toEqual([{ input: { port: 443 } }, { input: { port: 443, overrides: ["ssh-session"] } }, { input: { port: 443 } }]))
  await waitFor(() => expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(false))
  expect(within(dialog).queryByRole("alert")).toBeNull()
})

test("a failed guard that is not overridable blocks the apply and offers no override", async () => {
  cdxRender({ [PLAN]: { body: cdxPlan({ guards: [cdxGuard({ overridable: false })] }) } })
  const dialog = await screen.findByRole("dialog")
  expect((await within(dialog).findByText("this change blocks your SSH session")).textContent).toBe("this change blocks your SSH session")
  expect(within(dialog).queryByRole("checkbox")).toBeNull()
  expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(true)
})

test("an irreversible plan applies only after its phrase is typed", async () => {
  const { calls } = cdxRender({ [PLAN]: { body: cdxPlan({ confirmation: "web-1" }) }, [APPLY]: { body: cdxChange() } })
  const dialog = await screen.findByRole("dialog")
  const user = userEvent.setup()
  const phrase = await within(dialog).findByLabelText("Type web-1 to confirm")
  const apply = within(dialog).getByRole("button", { name: "Apply" })
  await user.type(phrase, "web-")
  expect(apply.hasAttribute("disabled")).toBe(true)
  await user.type(phrase, "1")
  expect(apply.hasAttribute("disabled")).toBe(false)
  await user.click(apply)
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/apply"))?.body).toEqual({ planId: "p1", confirmation: "web-1" }))
})

test("a pending change counts down to its revert and can be confirmed", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  vi.setSystemTime(new Date("2026-10-23T08:00:00Z"))
  const pending = cdxChange({ state: "pending", revertDeadline: "2026-10-23T08:01:00Z" })
  const { calls } = cdxRender({
    [PLAN]: { body: cdxPlan() },
    [APPLY]: { body: pending },
    "GET /api/v1/changes/c1": () => ({ body: calls.some((c) => c.path.endsWith("/confirm")) ? cdxChange({ state: "confirmed" }) : pending }),
    "POST /api/v1/changes/c1/confirm": { body: cdxChange({ state: "confirmed" }) },
  })
  const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  expect((await within(dialog).findByRole("timer")).textContent).toBe("Reverts automatically in 60 s unless confirmed.")
  await act(async () => {
    await vi.advanceTimersByTimeAsync(5000)
  })
  expect(within(dialog).getByRole("timer").textContent).toBe("Reverts automatically in 55 s unless confirmed.")
  await user.click(within(dialog).getByRole("button", { name: "Confirm" }))
  expect((await within(dialog).findByText("confirmed")).textContent).toBe("confirmed")
  expect(within(dialog).queryByRole("timer")).toBeNull()
})

test("a pending change can be reverted", async () => {
  const pending = cdxChange({ state: "pending", revertDeadline: "2099-01-01T00:00:00Z" })
  const { calls } = cdxRender({
    [PLAN]: { body: cdxPlan() },
    [APPLY]: { body: pending },
    "GET /api/v1/changes/c1": () => ({ body: calls.some((c) => c.path.endsWith("/revert")) ? cdxChange({ state: "reverted" }) : pending }),
    "POST /api/v1/changes/c1/revert": { body: cdxChange({ state: "reverted" }) },
  })
  const user = userEvent.setup()
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  await user.click(await within(dialog).findByRole("button", { name: "Revert" }))
  expect((await within(dialog).findByText("reverted")).textContent).toBe("reverted")
  expect(within(dialog).queryByRole("alert")).toBeNull()
})

test("the confirm answer is shown even when the change cannot be read again", async () => {
  const problem = { type: "about:blank", title: "Unavailable", status: 503, detail: "the database is busy", code: "unavailable" }
  cdxRender({
    [PLAN]: { body: cdxPlan() },
    [APPLY]: { body: cdxChange({ state: "pending", revertDeadline: "2099-01-01T00:00:00Z" }) },
    "GET /api/v1/changes/c1": { status: 503, body: problem },
    "POST /api/v1/changes/c1/confirm": { body: cdxChange({ state: "confirmed" }) },
  })
  const user = userEvent.setup()
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  await user.click(await within(dialog).findByRole("button", { name: "Confirm" }))
  expect((await within(dialog).findByText("confirmed")).textContent).toBe("confirmed")
  expect(within(dialog).queryByRole("button", { name: "Revert" })).toBeNull()
  expect(within(dialog).queryByRole("timer")).toBeNull()
})

test("a secret output reaches onApplied but not the query cache", async () => {
  const created = cdxChange({ output: { token: "dpe_secret" } })
  // A failed refetch leaves the cached change as the dialog first stored it.
  const problem = { type: "about:blank", title: "Unavailable", status: 503, detail: "the database is busy", code: "unavailable" }
  const { onApplied, client } = cdxRender({ [PLAN]: { body: cdxPlan() }, [APPLY]: { body: created }, "GET /api/v1/changes/c1": { status: 503, body: problem } })
  const dialog = await screen.findByRole("dialog")
  await userEvent.setup().click(await within(dialog).findByRole("button", { name: "Apply" }))
  await within(dialog).findByText("completed")
  expect(onApplied).toHaveBeenCalledWith(created)
  expect(JSON.stringify(client.getQueryCache().getAll().map((q) => q.state.data))).not.toContain("dpe_secret")
})

test("an asynchronous composite apply answers 202 and shows its steps", async () => {
  const steps: Step[] = [
    { id: "ports", ordinal: 2, host: "h1", action: "cdx.ports.open/v1", state: "pending", attempt: 0, childChangeId: "", earlierChildChangeIds: null, childDeadline: null, error: null },
    { id: "network", ordinal: 1, host: "h1", action: "cdx.net.create/v1", state: "applied", attempt: 1, childChangeId: "k1", earlierChildChangeIds: null, childDeadline: null, error: null },
  ]
  const applying = cdxChange({ class: "composite", state: "applying" })
  cdxRender({
    [PLAN]: { body: cdxPlan() },
    [APPLY]: { status: 202, body: applying },
    "GET /api/v1/changes/c1": { body: applying },
    "GET /api/v1/changes/c1/steps": { body: { steps } },
  })
  const user = userEvent.setup()
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  expect((await within(dialog).findByText("applying")).textContent).toBe("applying")
  const list = await within(dialog).findByRole("list", { name: "Steps" })
  expect(within(list).getAllByRole("listitem").map((li) => li.textContent)).toEqual([
    "network (cdx.net.create/v1)applied",
    "ports (cdx.ports.open/v1)pending",
  ])
})

test("an action unavailable on the host is greyed out with the reason", async () => {
  cdxRender({
    [PLAN]: { body: cdxPlan() },
    [AVAILABILITY]: { body: { ...cdxAvailable, actions: [{ name: "cdx.rule.set", available: false, reason: "ufw is not installed" }] } },
  })
  const dialog = await screen.findByRole("dialog")
  expect((await within(dialog).findByText("ufw is not installed")).textContent).toBe("ufw is not installed")
  await within(dialog).findByLabelText("Planned changes")
  expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(true)
})

test("Apply waits for the availability check and stays disabled when it fails", async () => {
  const problem = { type: "about:blank", title: "Offline", status: 503, detail: "host h1 is offline", code: "host.offline" }
  cdxRender({ [PLAN]: { body: cdxPlan() }, [AVAILABILITY]: { status: 503, body: problem } })
  const dialog = await screen.findByRole("dialog")
  expect((await within(dialog).findByText("Availability unknown")).textContent).toBe("Availability unknown")
  expect(within(dialog).getByText(/host h1 is offline/).textContent).toBe("Whether the action is available could not be checked: host h1 is offline")
  await within(dialog).findByLabelText("Planned changes")
  expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(true)
})

// The last plan kept on screen passes every guard, so only the check that
// a plan was answered for the overrides now selected keeps Apply disabled.
test("a stale plan whose guards pass is not applied after a refused replan", async () => {
  const problem = { type: "about:blank", title: "Locked", status: 423, detail: "lock firewall is held by change c0", code: "lock.held" }
  let plans = 0
  const { calls } = cdxRender({
    [PLAN]: () => {
      plans++
      if (plans === 2) return { status: 423, body: problem }
      return { body: cdxPlan({ guards: [cdxGuard({ ok: true, overridden: true })] }) }
    },
    [APPLY]: { body: cdxChange() },
  })
  const dialog = await screen.findByRole("dialog")
  const user = userEvent.setup()
  await waitFor(() => expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(false))
  await user.click(within(dialog).getByRole("checkbox", { name: "Override ssh-session" }))
  expect((await within(dialog).findByRole("alert")).textContent).toBe("lock firewall is held by change c0")
  expect(within(dialog).getByLabelText("Planned changes")).toBeTruthy()
  const apply = within(dialog).getByRole("button", { name: "Apply" })
  expect(apply.hasAttribute("disabled")).toBe(true)
  await user.click(apply)
  expect(calls.some((c) => c.path.endsWith("/apply"))).toBe(false)
})

test("a refused plan and a failed apply are shown", async () => {
  const problem = { type: "about:blank", title: "Locked", status: 423, detail: "lock firewall is held by change c0", code: "lock.held" }
  cdxRender({ [PLAN]: { status: 423, body: problem } })
  const dialog = await screen.findByRole("dialog")
  expect((await within(dialog).findByRole("alert")).textContent).toBe("lock firewall is held by change c0")
})

test("a page can show a refused plan in its own way, and leaves other errors as they are", async () => {
  const refused = (code: string): StubHandler => ({ status: 422, body: { type: "about:blank", title: "Refused", status: 422, detail: "the plan is refused", code, errors: [{ path: "/ports/0", message: "in use" }] } })
  const refusal: ChangeDialogProps["refusal"] = ({ code, fields }) => (code === "cdx.refused" ? <p>{fields.map((f) => `${f.path} ${f.message}`)}</p> : null)
  const { unmount } = cdxRender({ [PLAN]: refused("cdx.refused") }, { refusal })
  expect(await screen.findByText("/ports/0 in use")).toBeTruthy()
  expect(screen.queryByText("the plan is refused")).toBeNull()
  unmount()
  cdxRender({ [PLAN]: refused("cdx.other") }, { refusal })
  expect((await screen.findByRole("alert")).textContent).toBe("the plan is refused")
})

test("says what a running change waits for until it ends", async () => {
  const user = userEvent.setup()
  let state = "applying"
  const { client } = cdxRender(
    { [PLAN]: { body: cdxPlan() }, [APPLY]: () => ({ status: 202, body: cdxChange({ state }) }), "GET /api/v1/changes/c1": () => ({ body: cdxChange({ state }) }) },
    { doing: "Waits for the rule" },
  )
  await waitFor(() => expect((screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement).disabled).toBe(false))
  await user.click(screen.getByRole("button", { name: "Apply" }))
  expect(await screen.findByText("Waits for the rule")).toBeTruthy()
  state = "completed"
  await client.invalidateQueries({ queryKey: ["change", "c1"] })
  expect(await screen.findByTestId("change-done")).toBeTruthy()
  expect(screen.queryByText("Waits for the rule")).toBeNull()
})

test("a change that failed shows its error", async () => {
  cdxRender({
    [PLAN]: { body: cdxPlan() },
    [APPLY]: { body: cdxChange({ state: "failed", error: { code: "internal", message: "ufw exited with status 1" } }) },
  })
  const dialog = await screen.findByRole("dialog")
  await userEvent.setup().click(await within(dialog).findByRole("button", { name: "Apply" }))
  expect((await within(dialog).findByRole("alert")).textContent).toBe("ufw exited with status 1")
})

test("a plan given as a prop is shown and applied without planning", async () => {
  const { calls } = cdxRender({ [APPLY]: { body: cdxChange() } }, { input: undefined, plan: cdxPlan({ planId: "r1" }) })
  const dialog = await screen.findByRole("dialog")
  await userEvent.setup().click(await within(dialog).findByRole("button", { name: "Apply" }))
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/apply"))?.body).toEqual({ planId: "r1" }))
  expect(calls.some((c) => c.path.endsWith("/plan"))).toBe(false)
})

const cdxFormPlan = (guards: Guard[]) => cdxPlan({ planId: "form", diff: [{ op: "+", text: "planned by the form" }], guards })
const cdxApplyButton = () => screen.getByRole<HTMLButtonElement>("button", { name: "Apply" })
const cdxOverride = () => screen.getByRole<HTMLButtonElement>("checkbox", { name: "Override ssh-session" })

test("a form's plan is applied as it is while no guard is overridden", async () => {
  const { calls } = cdxRender({ [APPLY]: { body: cdxChange() } }, { plan: cdxFormPlan([cdxGuard({ ok: true })]) })
  await waitFor(() => expect(cdxApplyButton().disabled).toBe(false))
  await userEvent.setup().click(cdxApplyButton())
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/apply"))?.body).toEqual({ planId: "form" }))
  expect(calls.some((c) => c.path.endsWith("/plan"))).toBe(false)
})

test("a guard that fails in a form's plan can be overridden: the dialog plans again and applies what it got", async () => {
  let answer: () => void = () => {}
  const { calls } = cdxRender(
    {
      [PLAN]: () => new Promise((resolve) => (answer = () => resolve({ body: cdxPlan({ planId: "own", guards: [cdxGuard({ ok: true, overridden: true })] }) }))),
      [APPLY]: { body: cdxChange() },
    },
    { plan: cdxFormPlan([cdxGuard()]) },
  )
  const plans = () => calls.filter((c) => c.path.endsWith("/plan")).map((c) => c.body)
  const user = userEvent.setup()
  expect((await screen.findByLabelText("Planned changes")).textContent).toBe("+ planned by the form")
  await waitFor(() => expect(calls.some((c) => c.path.endsWith("/availability"))).toBe(true))
  expect([cdxApplyButton().disabled, plans()]).toEqual([true, []])

  await user.click(cdxOverride())
  await waitFor(() => expect(plans()).toEqual([{ input: { port: 443, overrides: ["ssh-session"] } }]))
  // The form's plan stays, and with it the check box and its focus.
  expect(screen.getByLabelText("Planned changes").textContent).toBe("+ planned by the form")
  expect([document.activeElement === cdxOverride(), cdxOverride().getAttribute("aria-checked"), cdxApplyButton().disabled]).toEqual([true, "true", true])
  await act(async () => answer())
  expect(await screen.findByText("overridden")).toBeTruthy()
  expect(screen.getByLabelText("Planned changes").textContent).toBe("+ allow 443/tcp  default deny")
  await waitFor(() => expect(cdxApplyButton().disabled).toBe(false))

  // Without the tick it is the form's plan again, which needs no new one.
  await user.click(cdxOverride())
  expect(screen.getByLabelText("Planned changes").textContent).toBe("+ planned by the form")
  expect([cdxApplyButton().disabled, plans().length]).toEqual([true, 1])

  await user.click(cdxOverride())
  await waitFor(() => expect(plans()).toHaveLength(2))
  await act(async () => answer())
  await waitFor(() => expect(cdxApplyButton().disabled).toBe(false))
  await user.click(cdxApplyButton())
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/apply"))?.body).toEqual({ planId: "own" }))
})

test.each<[string, Partial<ChangeDialogProps>]>([
  ["a form's", { plan: cdxFormPlan([cdxGuard()]) }],
  ["the dialog's own", {}],
])("while %s plan is made again, Apply is busy and it is said", async (_, props) => {
  let answer: () => void = () => {}
  cdxRender(
    {
      [PLAN]: ({ body }) =>
        (body as { input: { overrides?: string[] } }).input.overrides === undefined
          ? { body: cdxPlan({ guards: [cdxGuard()] }) }
          : new Promise((resolve) => (answer = () => resolve({ body: cdxPlan({ guards: [cdxGuard({ ok: true, overridden: true })] }) }))),
    },
    props,
  )
  const said = () => [screen.getByRole("status", { name: "Change progress" }).textContent, cdxApplyButton().getAttribute("aria-busy")]
  const box = await screen.findByRole("checkbox", { name: "Override ssh-session" })
  await waitFor(() => expect(said()).toEqual(["", "false"]))
  await userEvent.setup().click(box)
  await waitFor(() => expect(said()).toEqual(["Planning the change", "true"]))
  await act(async () => answer())
  await waitFor(() => expect(said()).toEqual(["", "false"]))
})

// cdxTwoGuards opens a form's plan that two guards refuse. Each plan the dialog
// asks for waits for its answer, by the guards it overrides.
function cdxTwoGuards() {
  const guards = (overrides: string[]) => ["one", "two"].map((id) => cdxGuard({ id, message: `${id} refuses`, ok: overrides.includes(id), overridden: overrides.includes(id) }))
  const answers = new Map<string, (r: StubResponse) => void>()
  cdxRender(
    {
      [PLAN]: ({ body }) => {
        const { overrides } = (body as { input: { overrides: string[] } }).input
        return new Promise((resolve) => answers.set(overrides.join(), (r) => resolve({ body: cdxPlan({ guards: guards(overrides) }), ...r })))
      },
    },
    { plan: cdxFormPlan(guards([])) },
  )
  const user = userEvent.setup()
  const toggle = (id: string) => user.click(screen.getByRole("checkbox", { name: `Override ${id}` }))
  const answer = async (id: string, r: StubResponse = {}) => {
    await waitFor(() => expect(answers.has(id)).toBe(true))
    await act(async () => answers.get(id)!(r))
  }
  const shown = () => [
    screen.getByLabelText("Planned changes").textContent,
    ...within(screen.getByRole("list", { name: "Guards" })).getAllByRole("listitem").map((g) => `${g.firstElementChild?.textContent} ${within(g).getByRole("checkbox").getAttribute("aria-checked")}`),
  ]
  return { toggle, answer, shown }
}

const CDX_TWO_TICKED = ["+ planned by the form", "failedone false", "failedtwo true"]

test("the form's plan stays on the screen while another guard is overridden in place of the first", async () => {
  const { toggle, answer, shown } = cdxTwoGuards()
  await toggle("one")
  await answer("one")
  await waitFor(() => expect(shown()).toEqual(["+ allow 443/tcp  default deny", "overriddenone true", "failedtwo false"]))
  await toggle("one")
  await toggle("two")
  expect(shown()).toEqual(CDX_TWO_TICKED)
  await answer("two", { status: 423, body: { type: "about:blank", title: "Locked", status: 423, detail: "lock firewall is held by change c0", code: "lock.held" } })
  expect((await screen.findByRole("alert")).textContent).toBe("lock firewall is held by change c0")
  expect(shown()).toEqual(CDX_TWO_TICKED)
})

test("the answer for a guard that is no longer overridden comes too late to be shown", async () => {
  const { toggle, answer, shown } = cdxTwoGuards()
  await toggle("one")
  await toggle("one")
  await answer("one")
  await toggle("two")
  expect(shown()).toEqual(CDX_TWO_TICKED)
})

test("a plan given without its input offers no override", async () => {
  cdxRender({}, { input: undefined, plan: cdxFormPlan([cdxGuard()]) })
  expect(await screen.findByText("this change blocks your SSH session")).toBeTruthy()
  expect(screen.queryByRole("checkbox")).toBeNull()
})

test("the planned dialog has no accessibility violations", async () => {
  cdxRender({ [PLAN]: { body: cdxPlan({ guards: [cdxGuard()], confirmation: "web-1" }) } })
  const dialog = await screen.findByRole("dialog")
  await within(dialog).findByLabelText("Planned changes")
  expect(await axe(dialog)).toHaveNoViolations()
})

const cdxRevertible = { name: "cdx.rule.set", version: 1, hostId: "h1", module: "cdx", revertible: true }

test("a revertible action sends its revert timeout, 60 s unless changed", async () => {
  const { calls } = cdxRender({ [PLAN]: { body: cdxPlan() }, [APPLY]: { body: cdxChange() } }, { target: cdxRevertible })
  const dialog = await screen.findByRole("dialog")
  const field = await within(dialog).findByLabelText("Revert after (seconds)")
  expect((field as HTMLInputElement).value).toBe("60")
  await userEvent.setup().click(within(dialog).getByRole("button", { name: "Apply" }))
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/apply"))?.body).toEqual({ planId: "p1", confirmTimeoutSeconds: 60 }))
})

test("a changed revert timeout is sent with the apply", async () => {
  const { calls } = cdxRender({ [PLAN]: { body: cdxPlan() }, [APPLY]: { body: cdxChange() } }, { target: cdxRevertible })
  const dialog = await screen.findByRole("dialog")
  const user = userEvent.setup()
  const field = await within(dialog).findByLabelText("Revert after (seconds)")
  await user.clear(field)
  await user.type(field, "300")
  await user.click(within(dialog).getByRole("button", { name: "Apply" }))
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/apply"))?.body).toEqual({ planId: "p1", confirmTimeoutSeconds: 300 }))
})

test.each(["9", "901", "12.5", ""])("a revert timeout of %j keeps Apply disabled", async (typed) => {
  const { calls } = cdxRender({ [PLAN]: { body: cdxPlan() }, [APPLY]: { body: cdxChange() } }, { target: cdxRevertible })
  const dialog = await screen.findByRole("dialog")
  const user = userEvent.setup()
  const field = await within(dialog).findByLabelText("Revert after (seconds)")
  await waitFor(() => expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(false))
  await user.clear(field)
  if (typed !== "") await user.type(field, typed)
  expect(within(dialog).getByText("Enter a whole number of seconds from 10 to 900.").textContent).toBe("Enter a whole number of seconds from 10 to 900.")
  expect(field.getAttribute("aria-invalid")).toBe("true")
  const apply = within(dialog).getByRole("button", { name: "Apply" })
  expect(apply.hasAttribute("disabled")).toBe(true)
  await user.click(apply)
  expect(calls.some((c) => c.path.endsWith("/apply"))).toBe(false)
})

test("an action that is not revertible asks for no revert timeout", async () => {
  cdxRender({ [PLAN]: { body: cdxPlan() } })
  const dialog = await screen.findByRole("dialog")
  await within(dialog).findByLabelText("Planned changes")
  expect(within(dialog).queryByLabelText("Revert after (seconds)")).toBeNull()
})

test("the revert timeout field has no accessibility violations", async () => {
  cdxRender({ [PLAN]: { body: cdxPlan() } }, { target: cdxRevertible })
  const dialog = await screen.findByRole("dialog")
  await within(dialog).findByLabelText("Revert after (seconds)")
  expect(await axe(dialog)).toHaveNoViolations()
})

function cdxStep(over: Partial<Step> = {}): Step {
  return {
    id: "ports", ordinal: 1, host: "h1", action: "cdx.ports.open/v1", state: "applied", attempt: 1, childChangeId: "k1",
    earlierChildChangeIds: null, childDeadline: null, error: null, ...over,
  }
}

const cdxAwaiting = () => cdxChange({ class: "composite", state: "awaiting_confirmation" })

test("a composite awaiting confirmation counts down to its last step's deadline and can be confirmed", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  vi.setSystemTime(new Date("2026-10-23T08:00:00Z"))
  const steps = [
    cdxStep({ id: "network", ordinal: 1, action: "cdx.net.create/v1", childDeadline: "2026-10-23T08:00:10Z" }),
    cdxStep({ id: "ports", ordinal: 2, childDeadline: "2026-10-23T08:01:00Z" }),
  ]
  const completed = cdxChange({ class: "composite", state: "completed" })
  const { calls } = cdxRender({
    [PLAN]: { body: cdxPlan() },
    [APPLY]: { status: 202, body: cdxAwaiting() },
    "GET /api/v1/changes/c1": () => ({ body: calls.some((c) => c.path.endsWith("/confirm")) ? completed : cdxAwaiting() }),
    "GET /api/v1/changes/c1/steps": { body: { steps } },
    "POST /api/v1/changes/c1/confirm": { body: completed },
  })
  const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  expect((await within(dialog).findByRole("timer")).textContent).toBe("Reverts automatically in 60 s unless confirmed.")
  await act(async () => {
    await vi.advanceTimersByTimeAsync(5000)
  })
  expect(within(dialog).getByRole("timer").textContent).toBe("Reverts automatically in 55 s unless confirmed.")
  await user.click(within(dialog).getByRole("button", { name: "Confirm" }))
  expect((await within(dialog).findByText("completed")).textContent).toBe("completed")
  expect(calls.some((c) => c.method === "POST" && c.path === "/api/v1/changes/c1/confirm")).toBe(true)
  expect(within(dialog).queryByRole("timer")).toBeNull()
  expect(within(dialog).queryByRole("button", { name: "Confirm" })).toBeNull()
})

test("a composite awaiting confirmation can be reverted", async () => {
  const undoing = cdxChange({ class: "composite", state: "undoing" })
  const { calls } = cdxRender({
    [PLAN]: { body: cdxPlan() },
    [APPLY]: { status: 202, body: cdxAwaiting() },
    "GET /api/v1/changes/c1": () => ({ body: calls.some((c) => c.path.endsWith("/revert")) ? undoing : cdxAwaiting() }),
    "GET /api/v1/changes/c1/steps": { body: { steps: [cdxStep({ childDeadline: "2099-01-01T00:00:00Z" })] } },
    "POST /api/v1/changes/c1/revert": { body: undoing },
  })
  const user = userEvent.setup()
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  await user.click(await within(dialog).findByRole("button", { name: "Revert" }))
  expect((await within(dialog).findByText("undoing")).textContent).toBe("undoing")
  expect(calls.some((c) => c.method === "POST" && c.path === "/api/v1/changes/c1/revert")).toBe(true)
  expect(within(dialog).queryByRole("button", { name: "Revert" })).toBeNull()
  expect(within(dialog).queryByRole("button", { name: "Confirm" })).toBeNull()
})

test("a composite awaiting confirmation whose last step has no deadline offers Confirm and Revert without a countdown", async () => {
  cdxRender({
    [PLAN]: { body: cdxPlan() },
    [APPLY]: { status: 202, body: cdxAwaiting() },
    "GET /api/v1/changes/c1": { body: cdxAwaiting() },
    "GET /api/v1/changes/c1/steps": { body: { steps: [cdxStep()] } },
  })
  const dialog = await screen.findByRole("dialog")
  await userEvent.setup().click(await within(dialog).findByRole("button", { name: "Apply" }))
  await within(dialog).findByRole("button", { name: "Confirm" })
  expect(within(dialog).getByRole("button", { name: "Revert" })).toBeTruthy()
  await within(dialog).findByRole("list", { name: "Steps" })
  expect(within(dialog).queryByRole("timer")).toBeNull()
})

test("a composite that is still applying offers neither Confirm nor Revert", async () => {
  const applying = cdxChange({ class: "composite", state: "applying" })
  cdxRender({
    [PLAN]: { body: cdxPlan() },
    [APPLY]: { status: 202, body: applying },
    "GET /api/v1/changes/c1": { body: applying },
    "GET /api/v1/changes/c1/steps": { body: { steps: [cdxStep({ state: "applying", childDeadline: "2099-01-01T00:00:00Z" })] } },
  })
  const dialog = await screen.findByRole("dialog")
  await userEvent.setup().click(await within(dialog).findByRole("button", { name: "Apply" }))
  await within(dialog).findByRole("list", { name: "Steps" })
  expect(within(dialog).queryByRole("button", { name: "Confirm" })).toBeNull()
  expect(within(dialog).queryByRole("button", { name: "Revert" })).toBeNull()
  expect(within(dialog).queryByRole("timer")).toBeNull()
})

test("the header reserves room for the close button at its end", async () => {
  cdxRender({ [PLAN]: { body: cdxPlan() } })
  const dialog = await screen.findByRole("dialog")
  const header = within(dialog).getByRole("heading", { name: "Allow HTTPS" }).parentElement
  expect(header?.classList.contains("pe-7")).toBe(true)
})

test("A13: plan, confirm and apply as a stepper; diff lines carry add, change or remove icons", async () => {
  cdxRender({ [PLAN]: { body: cdxPlan({ diff: [{ op: "+", text: "jq 1.7" }, { op: "~", text: "curl 1 → 2" }, { op: "-", text: "mawk" }, { op: " ", text: "context" }] }) } })
  const steps = within(await screen.findByRole("list", { name: "Progress" }))
  expect(steps.getAllByRole("listitem").map((li) => li.textContent)).toEqual(["Plan", "Confirm", "Apply"])
  const diff = within(await screen.findByLabelText("Planned changes"))
  diff.getByRole("img", { name: "Add" })
  diff.getByRole("img", { name: "Change" })
  diff.getByRole("img", { name: "Remove" })
  expect(diff.getAllByRole("img")).toHaveLength(3)
  expect(screen.getByLabelText("Planned changes").textContent).toBe("+ jq 1.7~ curl 1 → 2- mawk  context")
})

const stepStates = () => within(screen.getByRole("list", { name: "Progress" })).getAllByRole("listitem").map((li) => li.getAttribute("data-status"))

test("UI-8: the stepper moves from plan to confirm to done, and marks a refused plan or a failed change as failed", async () => {
  const problem = { type: "about:blank", title: "Locked", status: 423, detail: "lock firewall is held by change c0", code: "lock.held" }
  const refused = cdxRender({ [PLAN]: { status: 423, body: problem } })
  await screen.findByText("lock firewall is held by change c0")
  expect(stepStates()).toEqual(["error", "off", "off"])
  refused.unmount()

  cdxRender({ [PLAN]: { body: cdxPlan() }, [APPLY]: { body: cdxChange() } })
  await screen.findByLabelText("Planned changes")
  expect(stepStates()).toEqual(["ok", "info", "off"])
  await userEvent.setup().click(screen.getByRole("button", { name: "Apply" }))
  await screen.findByText("completed")
  expect(stepStates()).toEqual(["ok", "ok", "ok"])
})

test("UI-8: a change that fails after its apply marks the Apply step failed", async () => {
  const failed = cdxChange({ state: "failed", error: { code: "apply.failed", message: "the host refused" } })
  cdxRender({ [PLAN]: { body: cdxPlan() }, [APPLY]: { body: failed }, "GET /api/v1/changes/c1": { body: failed } })
  await screen.findByLabelText("Planned changes")
  await userEvent.setup().click(screen.getByRole("button", { name: "Apply" }))
  await screen.findByText("the host refused")
  expect(stepStates()).toEqual(["ok", "ok", "error"])
})
