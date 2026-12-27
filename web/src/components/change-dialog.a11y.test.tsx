import { useState } from "react"
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"
import type { Change, Guard, Plan, Step } from "@/api/types"
import { stateLabel } from "@/lib/change-state"
import { expectNoAxeViolations, focusedName, tabSequence } from "@/test/a11y"
import { renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { ChangeDialog, type ChangeDialogProps } from "./change-dialog"

const PLAN = "POST /api/v1/hosts/h1/actions/cda.rule.set/v1/plan"
const APPLY = "POST /api/v1/hosts/h1/actions/cda.rule.set/v1/apply"
const AVAILABILITY = "GET /api/v1/hosts/h1/modules/cda/availability"

const cdaAvailable = { module: "cda", available: true, reason: null, actions: [{ name: "cda.rule.set", available: true, reason: null }] }
const cdaTarget = { name: "cda.rule.set", version: 1, hostId: "h1", module: "cda", revertible: true }

function cdaPlan(over: Partial<Plan> = {}): Plan {
  return {
    planId: "p1", hostId: "h1", action: "cda.rule.set", version: 1, inputHash: "h",
    diff: [{ op: "+", text: "allow 443/tcp" }, { op: " ", text: "default deny" }], guards: [],
    expiresAt: "2026-10-23T09:00:00Z", confirmation: null, ...over,
  }
}

function cdaGuard(over: Partial<Guard> = {}): Guard {
  return { id: "ssh-session", ok: false, message: "this change blocks your SSH session", overridable: true, overridden: false, ...over }
}

function cdaChange(over: Partial<Change> = {}): Change {
  return {
    id: "c1", hostId: "h1", action: "cda.rule.set", version: 1, class: "revertible", state: "completed", actor: "user:u1",
    createdAt: "2026-10-23T08:00:00Z", updatedAt: "2026-10-23T08:00:00Z", revertDeadline: null, output: null, error: null,
    compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null, ...over,
  }
}

// CdaHarness opens the dialog from a button, as every caller does, so the
// focus the dialog must give back has an element to return to.
function CdaHarness(props: Partial<ChangeDialogProps>) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open the change
      </button>
      <ChangeDialog open={open} onOpenChange={setOpen} title="Allow HTTPS" target={cdaTarget} input={{ port: 443 }} {...props} />
    </>
  )
}

async function cdaOpen(routes: Record<string, StubHandler>, props: Partial<ChangeDialogProps> = {}, setup: Parameters<typeof userEvent.setup>[0] = {}) {
  const calls = stubFetch({ [AVAILABILITY]: { body: cdaAvailable }, ...routes })
  const user = userEvent.setup(setup)
  const { client } = renderWithProviders(<CdaHarness {...props} />)
  await user.click(screen.getByRole("button", { name: "Open the change" }))
  const dialog = await screen.findByRole("dialog", { name: "Allow HTTPS" })
  return { calls, user, dialog, client }
}

test("the unavailable and availability-unknown alerts keep the heading order", async () => {
  const off = await cdaOpen({
    [AVAILABILITY]: { body: { ...cdaAvailable, available: false, reason: "UFW is not installed." } },
    [PLAN]: { body: cdaPlan() },
  })
  await within(off.dialog).findByText("UFW is not installed.")
  expect(within(off.dialog).getByRole("heading", { level: 3, name: "Unavailable" })).toBeTruthy()
  await expectNoAxeViolations(off.dialog)
})

test("the availability-unknown alert keeps the heading order", async () => {
  const { dialog } = await cdaOpen({
    [AVAILABILITY]: { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the agent is offline", code: "host.offline" } },
    [PLAN]: { body: cdaPlan() },
  })
  expect(await within(dialog).findByRole("heading", { level: 3, name: "Availability unknown" })).toBeTruthy()
  await expectNoAxeViolations(dialog)
})

afterEach(() => {
  vi.useRealTimers()
})

// cdaLate answers as handler does, one second of the fake clock late. Under
// shouldAdvanceTime real time moves the fake clock, so this is what a loaded
// test host does to the seconds spent opening, planning and applying.
function cdaLate(handler: StubHandler): StubHandler {
  return (call) => {
    vi.setSystemTime(Date.now() + 1000)
    return typeof handler === "function" ? handler(call) : handler
  }
}

// cdaPendingAnswer answers with a pending change whose revert deadline is
// offset ms past the fake clock at its first answer, and with that same change
// after. A deadline fixed before the dialog opens would lose to the countdown
// whatever time the clock gains while the dialog opens, plans and applies.
function cdaPendingAnswer(offset: number): StubHandler {
  let pending: Change | undefined
  return () => {
    pending ??= cdaChange({ state: "pending", revertDeadline: new Date(Date.now() + offset).toISOString() })
    return { body: pending }
  }
}

test("a planned change with a failed guard and a typed confirmation has no violations", async () => {
  const { dialog } = await cdaOpen({ [PLAN]: { body: cdaPlan({ guards: [cdaGuard()], confirmation: "web-1" }) } })
  await within(dialog).findByRole("checkbox", { name: "Override ssh-session" })
  await expectNoAxeViolations(dialog)
})

test("a guard that was overridden has no violations", async () => {
  let plans = 0
  const { dialog, user } = await cdaOpen({
    [PLAN]: () => {
      plans++
      return { body: cdaPlan({ guards: [cdaGuard({ ok: plans > 1, overridden: plans > 1 })] }) }
    },
  })
  await user.click(await within(dialog).findByRole("checkbox", { name: "Override ssh-session" }))
  await within(dialog).findByText("Overridden")
  await waitFor(() => expect(within(dialog).getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(false))
  await expectNoAxeViolations(dialog)
})

test("an applying composite with its steps has no violations", async () => {
  const steps: Step[] = [
    { id: "network", ordinal: 1, host: "h1", action: "cda.net.create/v1", state: "applied", attempt: 1, childChangeId: "k1", earlierChildChangeIds: null, childDeadline: null, error: null },
    { id: "ports", ordinal: 2, host: "h1", action: "cda.ports.open/v1", state: "pending", attempt: 0, childChangeId: "", earlierChildChangeIds: null, childDeadline: null, error: null },
  ]
  const applying = cdaChange({ class: "composite", state: "applying" })
  const { dialog, user } = await cdaOpen({
    [PLAN]: { body: cdaPlan() },
    [APPLY]: { status: 202, body: applying },
    "GET /api/v1/changes/c1": { body: applying },
    "GET /api/v1/changes/c1/steps": { body: { steps } },
  })
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  await within(dialog).findByRole("list", { name: "Steps" })
  await expectNoAxeViolations(dialog)
})

test("a pending change with its countdown, Confirm and Revert has no violations", async () => {
  const pending = cdaChange({ state: "pending", revertDeadline: "2099-01-01T00:00:00Z" })
  const { dialog, user } = await cdaOpen({ [PLAN]: { body: cdaPlan() }, [APPLY]: { body: pending }, "GET /api/v1/changes/c1": { body: pending } })
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  await within(dialog).findByRole("timer")
  expect(within(dialog).getByRole("button", { name: "Confirm" })).toBeTruthy()
  expect(within(dialog).getByRole("button", { name: "Revert" })).toBeTruthy()
  await expectNoAxeViolations(dialog)
})

test("a failed change has no violations", async () => {
  const failed = cdaChange({ state: "failed", error: { code: "internal", message: "ufw exited with status 1" } })
  const { dialog, user } = await cdaOpen({ [PLAN]: { body: cdaPlan() }, [APPLY]: { body: failed }, "GET /api/v1/changes/c1": { body: failed } })
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  expect((await within(dialog).findByRole("alert")).textContent).toBe("ufw exited with status 1")
  await expectNoAxeViolations(dialog)
})

test("Tab and Shift+Tab stay inside the dialog and wrap", async () => {
  const { dialog, user } = await cdaOpen({ [PLAN]: { body: cdaPlan({ guards: [cdaGuard()], confirmation: "web-1" }) } })
  await within(dialog).findByLabelText("Type web-1 to confirm")
  const forward: string[] = []
  for (let i = 0; i < 8; i++) {
    forward.push(...(await tabSequence(user, 1)))
    expect(dialog.contains(document.activeElement)).toBe(true)
  }
  expect(forward).toContain("Override ssh-session")
  expect(forward).toContain("Type web-1 to confirm")
  expect(new Set(forward).size).toBeLessThan(forward.length)
  const backward: string[] = []
  for (let i = 0; i < 8; i++) {
    backward.push(...(await tabSequence(user, 1, { backwards: true })))
    expect(dialog.contains(document.activeElement)).toBe(true)
  }
  expect(new Set(backward).size).toBeLessThan(backward.length)
})

test("Escape closes the dialog and returns focus to the button that opened it", async () => {
  const { dialog, user } = await cdaOpen({ [PLAN]: { body: cdaPlan() } })
  await within(dialog).findByLabelText("Planned changes")
  expect(dialog.contains(document.activeElement)).toBe(true)
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(focusedName()).toBe("Open the change")
})

test("the dialog keeps focus after Apply and Close returns it to the opener", async () => {
  const { dialog, user } = await cdaOpen({ [PLAN]: { body: cdaPlan() }, [APPLY]: { body: cdaChange() }, "GET /api/v1/changes/c1": { body: cdaChange() } })
  const apply = await within(dialog).findByRole("button", { name: "Apply" })
  await waitFor(() => expect(apply.hasAttribute("disabled")).toBe(false))
  apply.focus()
  await user.keyboard("{Enter}")
  await within(dialog).findByText("Completed")
  expect(dialog.contains(document.activeElement)).toBe(true)
  // The footer's Close comes before the corner button the dialog adds.
  const close = within(dialog).getAllByRole("button", { name: "Close" })[0]
  if (close === undefined) throw new Error("no Close button")
  await user.click(close)
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(focusedName()).toBe("Open the change")
})

const cdaStep: Step = { id: "ports", ordinal: 1, host: "h1", action: "cda.ports.open/v1", state: "applied", attempt: 1, childChangeId: "k1", earlierChildChangeIds: null, childDeadline: "2099-01-01T00:00:00Z", error: null }
const cdaWaiting = cdaChange({ state: "pending", revertDeadline: "2099-01-01T00:00:00Z" })
const cdaComposite = (state: string) => cdaChange({ class: "composite", state })

// cdaEnter opens the dialog and presses Enter on Apply; answer is the change as
// it stands from then on.
async function cdaEnter(answer: () => Change) {
  let ended: string | undefined
  const read = () => ({ body: ended === undefined ? answer() : { ...answer(), state: ended } })
  const end = (state: string) => () => {
    ended = state
    return read()
  }
  const { user, dialog, client } = await cdaOpen({
    [PLAN]: { body: cdaPlan() },
    [APPLY]: read,
    "GET /api/v1/changes/c1": read,
    "GET /api/v1/changes/c1/steps": { body: { steps: [cdaStep] } },
    "POST /api/v1/changes/c1/confirm": end("confirmed"),
    "POST /api/v1/changes/c1/revert": end("reverted"),
  })
  const apply = await within(dialog).findByRole("button", { name: "Apply" })
  await waitFor(() => expect(apply.hasAttribute("disabled")).toBe(false))
  apply.focus()
  await user.keyboard("{Enter}")
  return { user, dialog, client }
}

test.each([
  ["a change that reverts by itself", () => cdaWaiting],
  ["a composite", () => cdaComposite("awaiting_confirmation")],
])("Enter pressed again keeps %s open until it is confirmed, and then Close has the focus", async (_, answer) => {
  const { user, dialog } = await cdaEnter(answer)
  const confirm = await within(dialog).findByRole("button", { name: "Confirm" })
  await user.keyboard("{Enter}")
  expect(confirm.isConnected).toBe(true)
  expect(focusedName()).toBe("Applied change")
  expect(await tabSequence(user, 1)).toEqual(["Confirm"])
  await user.keyboard("{Enter}")
  await within(dialog).findByText("Confirmed")
  expect(focusedName()).toBe("Close")
  await user.keyboard("{Enter}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(focusedName()).toBe("Open the change")
})

test("a double click on Apply applies, and its second click does not close the change", async () => {
  const { dialog } = await cdaEnter(() => cdaWaiting)
  const confirm = await within(dialog).findByRole("button", { name: "Confirm" })
  const close = within(dialog).getAllByRole("button", { name: "Close" })[0]!
  fireEvent.click(close, { detail: 2 })
  expect(confirm.isConnected).toBe(true)
  fireEvent.click(close, { detail: 1 })
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
})

test("Close has the focus after Revert too", async () => {
  const { user, dialog } = await cdaEnter(() => cdaWaiting)
  ;(await within(dialog).findByRole("button", { name: "Revert" })).focus()
  await user.keyboard("{Enter}")
  await within(dialog).findByText("Reverted")
  expect(focusedName()).toBe("Close")
})

test("Enter pressed again keeps a change open that runs before it waits, also from Close", async () => {
  let state = "applying"
  const { user, dialog, client } = await cdaEnter(() => cdaComposite(state))
  const steps = await within(dialog).findByRole("list", { name: "Steps" })
  await user.keyboard("{Enter}")
  expect(steps.isConnected).toBe(true)
  expect(focusedName()).toBe("Applied change")
  within(dialog).getAllByRole("button", { name: "Close" })[0]!.focus()
  state = "awaiting_confirmation"
  await act(() => client.invalidateQueries({ queryKey: ["change", "c1"] }))
  const confirm = await within(dialog).findByRole("button", { name: "Confirm" })
  await user.keyboard("{Enter}")
  expect(confirm.isConnected).toBe(true)
  expect(focusedName()).toBe("Applied change")
})

test("a change that ends by itself leaves the focus where it is, or gives Close that of a button it takes away", async () => {
  let state = "applying"
  const { dialog, client } = await cdaEnter(() => (state === "pending" ? cdaWaiting : cdaChange({ state })))
  const turn = async (next: string) => {
    state = next
    await act(() => client.invalidateQueries({ queryKey: ["change", "c1"] }))
    await within(dialog).findByText(stateLabel(next))
  }
  await turn("completed")
  expect(focusedName()).toBe("Applied change")
  await turn("pending")
  within(dialog).getByRole("button", { name: "Confirm" }).focus()
  await turn("reverted")
  expect(focusedName()).toBe("Close")
})

test("the typed-confirmation and revert-timeout fields have labels and the timeout its help", async () => {
  const { dialog } = await cdaOpen({ [PLAN]: { body: cdaPlan({ confirmation: "web-1" }) } })
  const phrase = await within(dialog).findByLabelText("Type web-1 to confirm")
  expect(phrase.tagName).toBe("INPUT")
  expect(phrase.getAttribute("autocomplete")).toBe("off")
  const timeout = within(dialog).getByRole("spinbutton", { name: "Revert after (seconds)" })
  const help = document.getElementById(timeout.getAttribute("aria-describedby") ?? "")
  expect(help?.textContent).toBe("Unless you confirm the change within this time, it is reverted on the host.")
  expect(timeout.getAttribute("aria-invalid")).toBe("false")
})

test("the countdown announces itself politely at fixed points, not every second", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  vi.setSystemTime(new Date("2026-10-23T08:00:00Z"))
  const pending = cdaPendingAnswer(60_000)
  const { dialog, user } = await cdaOpen(
    { [PLAN]: { body: cdaPlan() }, [APPLY]: cdaLate(pending), "GET /api/v1/changes/c1": pending },
    {},
    { advanceTimers: vi.advanceTimersByTime },
  )
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  const timer = await within(dialog).findByRole("timer")
  expect(timer.closest('[aria-live="polite"], [aria-live="assertive"], [role="alert"], [role="status"]')).toBeNull()
  const progress = within(dialog).getByRole("status", { name: "Change progress" })
  expect(progress.getAttribute("aria-live")).toBe("polite")
  expect(progress.textContent).toBe("Reverts automatically in 60 seconds unless confirmed.")
  await act(async () => {
    await vi.advanceTimersByTimeAsync(5000)
  })
  expect(timer.textContent).toBe("Reverts automatically in 55 s unless confirmed.")
  expect(progress.textContent).toBe("Reverts automatically in 60 seconds unless confirmed.")
  await act(async () => {
    await vi.advanceTimersByTimeAsync(25000)
  })
  expect(progress.textContent).toBe("Reverts automatically in 30 seconds unless confirmed.")
  await act(async () => {
    await vi.advanceTimersByTimeAsync(20000)
  })
  expect(progress.textContent).toBe("Reverts automatically in 10 seconds unless confirmed.")
})

test("a countdown one second from its end is announced in the singular", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  vi.setSystemTime(new Date("2026-10-23T08:00:00Z"))
  const pending = cdaPendingAnswer(1000)
  const { dialog, user } = await cdaOpen(
    { [PLAN]: { body: cdaPlan() }, [APPLY]: cdaLate(pending), "GET /api/v1/changes/c1": pending },
    {},
    { advanceTimers: vi.advanceTimersByTime },
  )
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  await within(dialog).findByRole("timer")
  expect(within(dialog).getByRole("status", { name: "Change progress" }).textContent).toBe("Reverts automatically in 1 second unless confirmed.")
})

test("a tick that skips past both points is announced once", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  const start = new Date("2026-10-23T08:00:00Z").getTime()
  vi.setSystemTime(start)
  const pending = cdaPendingAnswer(60_000)
  const { dialog, user } = await cdaOpen(
    { [PLAN]: { body: cdaPlan() }, [APPLY]: cdaLate(pending), "GET /api/v1/changes/c1": pending },
    {},
    { advanceTimers: vi.advanceTimersByTime },
  )
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  const timer = await within(dialog).findByRole("timer")
  const progress = within(dialog).getByRole("status", { name: "Change progress" })
  expect(progress.textContent).toBe("Reverts automatically in 60 seconds unless confirmed.")
  // A suspended tab runs no timer: the next tick comes some 55 seconds in.
  vi.setSystemTime(start + 55_000)
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1000)
  })
  const left = Number(/in (\d+) s /.exec(timer.textContent ?? "")?.[1])
  expect(left).toBeLessThan(10)
  expect(progress.textContent).toBe(`Reverts automatically in ${left} seconds unless confirmed.`)
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1000)
  })
  expect(timer.textContent).toBe(`Reverts automatically in ${left - 1} s unless confirmed.`)
  expect(progress.textContent).toBe(`Reverts automatically in ${left} seconds unless confirmed.`)
})

test("a revert deadline that arrives after the apply shows its countdown at once and is announced once", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  vi.setSystemTime(new Date("2026-10-23T08:00:00Z"))
  const applying = cdaChange({ state: "applying" })
  const pending = cdaPendingAnswer(60_000)
  const { dialog, user } = await cdaOpen(
    { [PLAN]: { body: cdaPlan() }, [APPLY]: cdaLate({ status: 202, body: applying }), "GET /api/v1/changes/c1": pending },
    {},
    { advanceTimers: vi.advanceTimersByTime },
  )
  const progress = within(dialog).getByRole("status", { name: "Change progress" })
  const announced: string[] = []
  const observer = new MutationObserver(() => announced.push(progress.textContent ?? ""))
  observer.observe(progress, { childList: true, characterData: true, subtree: true })
  try {
    await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
    await within(dialog).findByRole("button", { name: "Confirm" })
    expect(within(dialog).getByRole("timer").textContent).toBe("Reverts automatically in 60 s unless confirmed.")
    await act(async () => {
      await Promise.resolve()
    })
    expect(progress.textContent).toBe("Reverts automatically in 60 seconds unless confirmed.")
    expect(announced).not.toContain("Change pending.")
  } finally {
    observer.disconnect()
  }
})

test("the outcome of an apply is announced politely", async () => {
  const { dialog, user } = await cdaOpen({ [PLAN]: { body: cdaPlan() }, [APPLY]: { body: cdaChange() }, "GET /api/v1/changes/c1": { body: cdaChange() } })
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  const progress = await within(dialog).findByRole("status", { name: "Change progress" })
  expect(progress.getAttribute("aria-live")).toBe("polite")
  expect(progress.textContent).toBe("Change completed.")
})

test("a composite awaiting confirmation with its steps, countdown, Confirm and Revert has no violations", async () => {
  const steps: Step[] = [
    { id: "ports", ordinal: 1, host: "h1", action: "cda.ports.open/v1", state: "applied", attempt: 1, childChangeId: "k1", earlierChildChangeIds: null, childDeadline: "2099-01-01T00:00:00Z", error: null },
  ]
  const awaiting = cdaChange({ class: "composite", state: "awaiting_confirmation" })
  const { dialog, user } = await cdaOpen({
    [PLAN]: { body: cdaPlan() },
    [APPLY]: { status: 202, body: awaiting },
    "GET /api/v1/changes/c1": { body: awaiting },
    "GET /api/v1/changes/c1/steps": { body: { steps } },
  })
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  await within(dialog).findByRole("timer")
  expect(within(dialog).getByRole("button", { name: "Confirm" })).toBeTruthy()
  expect(within(dialog).getByRole("button", { name: "Revert" })).toBeTruthy()
  await within(dialog).findByRole("list", { name: "Steps" })
  await expectNoAxeViolations(dialog)
})
