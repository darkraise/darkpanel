import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { expect, test } from "vitest"
import { HOSTS_QUERY_KEY, changeQueryKey } from "@/api/client"
import type { Change, Plan, Step } from "@/api/types"
import { makeHost, memberSession, renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { undoOffered } from "@/lib/undo"
import { ChangeActions } from "./change-actions"
import { ChangePage } from "./change"

function cacChange(over: Partial<Change> = {}): Change {
  return {
    id: "c1", hostId: "h1", action: "cdx.rule.set", version: 1, class: "compensable", state: "completed", actor: "user:u1",
    createdAt: "2026-10-23T08:00:00Z", updatedAt: "2026-10-23T08:05:00Z", revertDeadline: null, output: null, error: null,
    compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null, ...over,
  }
}

function cacRender(change: Change, routes: Record<string, StubHandler> = {}) {
  const calls = stubFetch(routes)
  const result = renderWithProviders(<ChangeActions change={change} />)
  return { calls, ...result }
}

const problem = (status: number, code: string, detail: string) => ({ status, body: { type: "about:blank", title: code, status, detail, code } })

test.each([
  ["a completed compensable change", {}, true],
  ["a failed one", { state: "failed" }, true],
  ["an interrupted one", { state: "interrupted" }, true],
  ["one that needs repair", { state: "needs_repair" }, true],
  ["a change whose action has no undo", { noUndo: true }, false],
  ["a revertible change", { class: "revertible" }, false],
  ["a composite", { class: "composite" }, false],
  ["an owned change", { owner: "engine" }, false],
  ["a composite's completed step", { parentChangeId: "p1" }, false],
  ["a composite's step that needs repair", { parentChangeId: "p1", state: "needs_repair" }, true],
  ["a reverted change", { state: "reverted" }, false],
  ["an applying change", { state: "applying" }, false],
] as Array<[string, Partial<Change>, boolean]>)("undo is offered for %s: %s", (_name, over, offered) => {
  expect(undoOffered(cacChange(over))).toBe(offered)
})

test.each<[string, Partial<Change>, boolean]>([
  ["a change of an operator's action", {}, true],
  ["a change of an admin's action", { needsAdmin: true }, false],
  ["one of an admin's action that needs repair", { needsAdmin: true, state: "needs_repair" }, false],
])("an operator of the host of %s", async (_, over, offered) => {
  stubFetch({ "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [makeHost({ id: "h1", scope: "operate" })] } } } })
  const { client } = renderWithProviders(<ChangeActions change={cacChange({ hostId: "h1", ...over })} />, { session: memberSession() })
  await waitFor(() => expect(client.getQueryData(HOSTS_QUERY_KEY)).toBeTruthy())
  await act(async () => undefined)
  expect(screen.queryAllByRole("button").length > 0).toBe(offered)
})

test("undo asks first and stores the answered change", async () => {
  const undoing = cacChange({ state: "undoing", owner: "undo" })
  const { calls, client } = cacRender(cacChange(), { "POST /api/v1/changes/c1/undo": { status: 202, body: undoing } })
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Undo" }))
  const dialog = screen.getByRole("dialog", { name: "Undo this change?" })
  await user.click(within(dialog).getByRole("button", { name: "Undo" }))
  await waitFor(() => expect(client.getQueryData(changeQueryKey("c1"))).toEqual(undoing))
  expect(calls.filter((c) => c.path === "/api/v1/changes/c1/undo").length).toBe(1)
  expect(screen.queryByRole("dialog")).toBeNull()
})

test.each([
  ["stacks.stack.deploy", true],
  ["docker.compose.update", true],
  ["cdx.rule.set", false],
])("the undo of %s says whether data stays converted", async (action, said) => {
  cacRender(cacChange({ action }))
  await userEvent.setup().click(screen.getByRole("button", { name: "Undo" }))
  expect(within(screen.getByRole("dialog", { name: "Undo this change?" })).queryByText(/needs its backup from before this change/) !== null).toBe(said)
})

const soon = () => new Date(Date.now() + 90_000).toISOString()

test("a change that waits for a word is confirmed on its page", async () => {
  const waiting = cacChange({ class: "revertible", state: "pending", revertDeadline: soon() })
  const { calls, client } = cacRender(waiting, { "POST /api/v1/changes/c1/confirm": { body: { ...waiting, state: "confirmed", revertDeadline: null } } })
  expect(screen.getByRole("timer").textContent).toMatch(/^Reverts in 1:(30|29)$/)
  await userEvent.setup().click(screen.getByRole("button", { name: "Confirm" }))
  await waitFor(() => expect(document.activeElement?.textContent).toBe("Confirmed. The change stays."))
  expect(calls.map((c) => [c.method, c.path])).toEqual([["POST", "/api/v1/changes/c1/confirm"]])
  expect(client.getQueryData<Change>(changeQueryKey("c1"))?.state).toBe("confirmed")
})

test("a composite that waits shows its last step's deadline and can be taken back", async () => {
  const waiting = cacChange({ class: "composite", state: "awaiting_confirmation" })
  const steps = [
    { ordinal: 1, id: "a", action: "x/v1", state: "completed", childChangeId: "c2", childDeadline: null, error: null },
    { ordinal: 2, id: "b", action: "y/v1", state: "applied", childChangeId: "c3", childDeadline: soon(), error: null },
  ]
  const { calls } = cacRender(waiting, {
    "GET /api/v1/changes/c1/steps": { body: { steps } },
    "POST /api/v1/changes/c1/revert": { body: { ...waiting, state: "undoing" } },
  })
  expect((await screen.findByRole("timer")).textContent).toMatch(/^Reverts in 1:(30|29)$/)
  await userEvent.setup().click(screen.getByRole("button", { name: "Revert" }))
  await waitFor(() => expect(document.activeElement?.textContent).toBe("Revert started."))
  expect(calls.filter((c) => c.method === "POST").map((c) => c.path)).toEqual(["/api/v1/changes/c1/revert"])
})

test("a step that waits leaves the word to its composite", () => {
  cacRender(cacChange({ class: "revertible", state: "pending", revertDeadline: soon(), parentChangeId: "p1" }))
  expect(screen.queryByRole("button", { name: "Confirm" })).toBeNull()
})

const STEP_UP_REQUIRED = problem(403, "auth.step_up_required", "enter an authenticator code to continue")

test("undo asks for step-up", async () => {
  const deleted = cacChange({ action: "jobs.job.delete" })
  const undoing = cacChange({ action: "jobs.job.delete", state: "undoing", owner: "undo" })
  let undos = 0
  const { calls, client } = cacRender(deleted, {
    "POST /api/v1/changes/c1/undo": () => (++undos === 1 ? STEP_UP_REQUIRED : { status: 202, body: undoing }),
    "POST /api/v1/auth/step-up": { status: 204 },
  })
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Undo" }))
  await user.click(within(screen.getByRole("dialog", { name: "Undo this change?" })).getByRole("button", { name: "Undo" }))
  const stepUp = await screen.findByRole("dialog", { name: "Enter your authenticator code" })
  expect(within(stepUp).getByText("This action needs your authenticator code")).toBeTruthy()
  await user.type(within(stepUp).getByLabelText("Authenticator code"), "123456")
  await user.click(within(stepUp).getByRole("button", { name: "Verify" }))
  await waitFor(() => expect(client.getQueryData(changeQueryKey("c1"))).toEqual(undoing))
  expect(calls.filter((c) => c.path === "/api/v1/changes/c1/undo").length).toBe(2)
})

test("an undo whose step-up is cancelled sends no retry", async () => {
  const { calls, client } = cacRender(cacChange({ action: "jobs.job.delete" }), {
    "POST /api/v1/changes/c1/undo": STEP_UP_REQUIRED,
    "POST /api/v1/auth/step-up": { status: 204 },
  })
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Undo" }))
  await user.click(within(screen.getByRole("dialog", { name: "Undo this change?" })).getByRole("button", { name: "Undo" }))
  await screen.findByRole("dialog", { name: "Enter your authenticator code" })
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Enter your authenticator code" })).toBeNull())
  expect(calls.filter((c) => c.path === "/api/v1/changes/c1/undo").length).toBe(1)
  expect(calls.some((c) => c.path === "/api/v1/auth/step-up")).toBe(false)
  expect(client.getQueryData(changeQueryKey("c1"))).toBeUndefined()
})

test("a refused undo stays open with the reason", async () => {
  cacRender(cacChange(), { "POST /api/v1/changes/c1/undo": problem(409, "core.undo_conflict", "lock docker was taken by a later change, docker.container.remove of web (change c2), which cannot be undone; make the change you need instead") })
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Undo" }))
  const dialog = screen.getByRole("dialog", { name: "Undo this change?" })
  await user.click(within(dialog).getByRole("button", { name: "Undo" }))
  const link = await within(await within(dialog).findByRole("alert")).findByRole("link", { name: "Remove a container (web)" })
  expect(link.getAttribute("href")).toBe("/changes/c2")
  // Another try would be refused as well.
  expect(within(dialog).queryByRole("button", { name: "Undo" })).toBeNull()
})

const LOCKED = "panel.example.com is in use by the panel; managed on the page "
test.each<[what: string, action: string, code: string, detail: string, said: string, page?: string]>([
  ["leads to the page that a refusal names", "cloudflare.record.create", "cloudflare.record_locked", `${LOCKED}"Panel exposure" (/hosts/h1/panel)`, `${LOCKED}Panel exposure`, "/hosts/h1/panel"],
  ["says of a DNS record who did not answer", "cloudflare.record.update", "cloud.unavailable", "Provider unavailable", "Cloudflare did not answer. Try again."],
  ["says no more of another provider than its answer", "tailnet.device.delete", "cloud.unavailable", "Provider unavailable", "Provider unavailable"],
])("the undo and the repair of a change %s", async (_, action, code, detail, said, page) => {
  const refused = problem(502, code, detail)
  const user = userEvent.setup()
  const { unmount } = cacRender(cacChange({ action }), { "POST /api/v1/changes/c1/undo": refused })
  await user.click(screen.getByRole("button", { name: "Undo" }))
  const dialog = screen.getByRole("dialog", { name: "Undo this change?" })
  expect(within(dialog).getByText("Darkpanel runs the change's inverse. It refuses when something since then stands in the way.")).toBeTruthy()
  await user.click(within(dialog).getByRole("button", { name: "Undo" }))
  const told = (alert: HTMLElement) => [alert.textContent, within(alert).queryByRole("link")?.getAttribute("href")]
  expect(told(await within(dialog).findByRole("alert"))).toEqual([said, page])
  unmount()
  cacRender(cacChange({ action, state: "needs_repair" }), { "POST /api/v1/changes/c1/repair": refused })
  await user.click(screen.getByRole("button", { name: "Repair" }))
  expect(told(await screen.findByRole("alert"))).toEqual([said, page])
})

test("a change that needs no repair and cannot be undone offers nothing", () => {
  cacRender(cacChange({ class: "revertible", state: "confirmed" }))
  expect(screen.queryByRole("region", { name: "Actions" })).toBeNull()
})

test("repair applies the plan it answers through the change dialog", async () => {
  const plan: Plan = {
    planId: "rp1", hostId: "h1", action: "cdx.rule.fix", version: 1, inputHash: "h", diff: [{ op: "+", text: "restore rule 443" }],
    guards: [], expiresAt: "2026-10-23T09:00:00Z", confirmation: null,
  }
  const { calls } = cacRender(cacChange({ state: "needs_repair" }), {
    "POST /api/v1/changes/c1/repair": { body: { plan } },
    "POST /api/v1/hosts/h1/actions/cdx.rule.fix/v1/apply": { body: cacChange({ id: "r1", action: "cdx.rule.fix" }) },
  })
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Repair" }))
  const dialog = await screen.findByRole("dialog", { name: "Repair the change" })
  expect(within(dialog).getByLabelText("Planned changes").textContent).toBe("+ restore rule 443")
  await user.click(within(dialog).getByRole("button", { name: "Apply" }))
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/apply"))?.body).toEqual({ planId: "rp1" }))
  expect(calls.find((c) => c.path.endsWith("/repair"))?.body).toEqual({})
  expect(calls.some((c) => c.path.endsWith("/plan"))).toBe(false)
})

test("a repair that changes more than Darkpanel's own rules asks first", async () => {
  const detail = "UFW's default for routed traffic changes to deny, and this traffic stops: wg0 to eth0; set manual: true to go on"
  const { calls } = cacRender(cacChange({ state: "needs_repair" }), {
    "POST /api/v1/changes/c1/repair": (call) =>
      (call.body as { input?: { manual?: boolean } }).input?.manual === true
        ? { status: 202, body: { change: cacChange({ state: "recovering", owner: "repair" }) } }
        : problem(409, "firewall.manual_required", detail),
  })
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Repair" }))
  const ask = await screen.findByRole("dialog", { name: "This changes more than Darkpanel's own rules" })
  expect(within(ask).getByText(detail)).toBeTruthy()
  await user.click(within(ask).getByRole("button", { name: "Change it anyway" }))
  await waitFor(() => expect(calls.filter((c) => c.path.endsWith("/repair")).map((c) => c.body)).toEqual([{}, { input: { manual: true } }]))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "This changes more than Darkpanel's own rules" })).toBeNull())
  expect(screen.queryByRole("alert")).toBeNull()
})

test("a repair that starts in place stores the change it answers", async () => {
  const recovering = cacChange({ state: "recovering", owner: "repair" })
  const { client } = cacRender(cacChange({ state: "needs_repair" }), { "POST /api/v1/changes/c1/repair": { status: 202, body: { change: recovering } } })
  await userEvent.setup().click(screen.getByRole("button", { name: "Repair" }))
  await waitFor(() => expect(client.getQueryData(changeQueryKey("c1"))).toEqual(recovering))
})

test("release needs a reason and reports the abandoned effects", async () => {
  const released = cacChange({ state: "abandoned" })
  const { calls, client } = cacRender(cacChange({ state: "needs_repair" }), {
    "POST /api/v1/changes/c1/release": { body: { change: released, abandoned: [{ seq: 1 }] } },
  })
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Release" }))
  const dialog = screen.getByRole("dialog", { name: "Release this change?" })
  await user.type(within(dialog).getByLabelText("Reason"), "  the key was deleted by hand ")
  await user.click(within(dialog).getByRole("button", { name: "Release" }))
  expect((await screen.findByText("Released. 1 effect abandoned.")).getAttribute("role")).toBe("status")
  expect(calls.find((c) => c.path.endsWith("/release"))?.body).toEqual({ reason: "the key was deleted by hand" })
  expect(client.getQueryData(changeQueryKey("c1"))).toEqual(released)
})

// Nothing bounds how long a host takes for a step, so a composite that waits
// for one can be given up as it is.
test.each([
  ["a composite at work", { class: "composite", owner: "composite", state: "applying" }, true],
  ["one whose host cannot be reached", { class: "composite", owner: "composite", state: "recovering" }, true],
  ["one that is being undone", { class: "composite", owner: "composite", state: "undoing" }, true],
  ["one that was released", { class: "composite", owner: "composite", state: "releasing" }, false],
  ["one that completed", { class: "composite", state: "completed" }, false],
  ["another change at work", { owner: "engine", state: "applying" }, false],
] as Array<[string, Partial<Change>, boolean]>)("release is offered for %s: %s", async (_name, over, offered) => {
  cacRender(cacChange({ hostId: null, ...over }))
  expect(screen.queryByRole("button", { name: "Release" }) !== null).toBe(offered)
  if (!offered) return
  await userEvent.setup().click(screen.getByRole("button", { name: "Release" }))
  expect(within(screen.getByRole("dialog", { name: "Release this change?" })).getByText(/runs no further step.*its host is still doing is not stopped/)).toBeTruthy()
})

test("a blank release reason is refused without a request", async () => {
  const { calls } = cacRender(cacChange({ state: "needs_repair" }), { "POST /api/v1/changes/c1/release": { body: { change: cacChange(), abandoned: [] } } })
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Release" }))
  const dialog = screen.getByRole("dialog", { name: "Release this change?" })
  await user.type(within(dialog).getByLabelText("Reason"), "   ")
  await user.click(within(dialog).getByRole("button", { name: "Release" }))
  expect((await within(dialog).findByRole("alert")).textContent).toBe("Enter why the change is given up")
  expect(calls.some((c) => c.path.endsWith("/release"))).toBe(false)
})

test("a refused repair shows the reason", async () => {
  cacRender(cacChange({ state: "needs_repair" }), { "POST /api/v1/changes/c1/repair": problem(409, "core.change_busy", "change c1 is being recovered") })
  await userEvent.setup().click(screen.getByRole("button", { name: "Repair" }))
  expect((await screen.findByRole("alert")).textContent).toBe("change c1 is being recovered")
  expect(screen.queryByRole("dialog")).toBeNull()
})

test("a refused step decision shows the reason", async () => {
  const steps: Step[] = [
    { id: "network", ordinal: 1, host: "h1", action: "cdx.net.create/v1", state: "applied", attempt: 1, childChangeId: "k1", earlierChildChangeIds: null, childDeadline: null, error: null },
  ]
  cacRender(cacChange({ class: "composite", state: "needs_repair" }), {
    "GET /api/v1/changes/c1/steps": { body: { steps } },
    "POST /api/v1/changes/c1/repair": problem(409, "request.invalid_input", "step network is not at the cursor"),
  })
  const user = userEvent.setup()
  const decide = await screen.findByRole("button", { name: "Decide step" })
  await user.click(screen.getByRole("radio", { name: "network (applied)" }))
  await user.click(decide)
  expect((await screen.findByRole("alert")).textContent).toBe("step network is not at the cursor")
})

test("a refused release stays open with the reason", async () => {
  cacRender(cacChange({ state: "needs_repair" }), { "POST /api/v1/changes/c1/release": problem(403, "auth.forbidden", "release needs the admin scope") })
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Release" }))
  const dialog = screen.getByRole("dialog", { name: "Release this change?" })
  await user.type(within(dialog).getByLabelText("Reason"), "stuck")
  await user.click(within(dialog).getByRole("button", { name: "Release" }))
  expect((await within(dialog).findByRole("alert")).textContent).toBe("release needs the admin scope")
})

test("a composite that needs repair decides one step", async () => {
  const steps: Step[] = [
    { id: "proxy", ordinal: 2, host: "h1", action: "cdx.proxy.add/v1", state: "applying", attempt: 1, childChangeId: "k2", earlierChildChangeIds: null, childDeadline: null, error: null },
    { id: "network", ordinal: 1, host: "h1", action: "cdx.net.create/v1", state: "applied", attempt: 1, childChangeId: "k1", earlierChildChangeIds: null, childDeadline: null, error: null },
  ]
  const { calls } = cacRender(cacChange({ class: "composite", state: "needs_repair" }), {
    "GET /api/v1/changes/c1/steps": { body: { steps } },
    "GET /api/v1/changes/c1": { body: cacChange({ class: "composite", state: "applying" }) },
    "POST /api/v1/changes/c1/repair": { status: 202, body: { change: cacChange({ class: "composite", state: "applying" }) } },
  })
  const user = userEvent.setup()
  expect(screen.queryByRole("button", { name: "Undo" })).toBeNull()
  const decide = await screen.findByRole("button", { name: "Decide step" })
  expect(decide.hasAttribute("disabled")).toBe(true)
  await user.click(screen.getByRole("radio", { name: "proxy (applying)" }))
  await user.click(screen.getByRole("radio", { name: "Applied" }))
  await user.click(decide)
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/repair"))?.body).toEqual({ step: "proxy", as: "applied" }))
})

test("the release report stays on the change page once the change is released", async () => {
  const released = cacChange({ state: "abandoned", updatedAt: "2026-10-23T08:10:00Z" })
  let current = cacChange({ state: "needs_repair" })
  stubFetch({
    "GET /api/v1/changes/c1": () => ({ body: current }),
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
    "POST /api/v1/changes/c1/release": () => {
      current = released
      return { body: { change: released, abandoned: [{ seq: 1 }, { seq: 2 }] } }
    },
  })
  const { client } = renderWithProviders(
    <Routes>
      <Route path="/changes/:changeId" element={<ChangePage />} />
    </Routes>,
    { path: "/changes/c1" },
  )
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Release" }))
  const dialog = screen.getByRole("dialog", { name: "Release this change?" })
  await user.type(within(dialog).getByLabelText("Reason"), "stuck")
  await user.click(within(dialog).getByRole("button", { name: "Release" }))
  await waitFor(() => expect(client.getQueryData(changeQueryKey("c1"))).toEqual(released))
  expect((await screen.findByText("Released. 2 effects abandoned.")).getAttribute("role")).toBe("status")
  expect(screen.queryByRole("button", { name: "Release" })).toBeNull()
})

test.each<[button: string, before: Partial<Change>, report: string]>([
  ["Undo", {}, "Undo started."],
  ["Revert", { class: "revertible", state: "pending", revertDeadline: soon() }, "Revert started."],
])("what %s reports still holds once the change is reverted", async (button, before, report) => {
  const undoing = cacChange({ ...before, state: "undoing", owner: "undo", revertDeadline: null })
  stubFetch({
    "GET /api/v1/changes/c1": { body: cacChange(before) },
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
    "POST /api/v1/changes/c1/undo": { status: 202, body: undoing },
    "POST /api/v1/changes/c1/revert": { body: undoing },
  })
  const { client } = renderWithProviders(
    <Routes>
      <Route path="/changes/:changeId" element={<ChangePage />} />
    </Routes>,
    { path: "/changes/c1" },
  )
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: button }))
  const dialog = screen.queryByRole("dialog")
  if (dialog) await user.click(within(dialog).getByRole("button", { name: button }))
  await screen.findByText("Undoing")
  act(() => void client.setQueryData(changeQueryKey("c1"), { ...undoing, state: "reverted", owner: null }))
  await screen.findByText("Reverted")
  expect(within(screen.getByRole("region", { name: "Actions" })).getByRole("status").textContent).toBe(report)
})
