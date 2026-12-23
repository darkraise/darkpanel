import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { formatDay } from "@/lib/format"
import { focusedName } from "@/test/a11y"
import { makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import * as fx from "./fixtures"
import { MonitorForm } from "./monitor-form"
import type { Monitor } from "./types"

const action = (name: string, op = "read") => `POST /api/v1/actions/${name}/v1/${op}`
const ok = (output: unknown): StubResponse => ({ body: { output } })
const refused = (status: number, code: string, detail: string, errors: { path: string; message: string }[] = []): StubResponse => ({
  status, body: { type: "about:blank", title: "Refused", status, detail, code, errors },
})
const invalid = (path: string, message: string) => refused(422, "request.invalid_input", "the input is invalid", [{ path, message }])

const TEST = action("monitors.monitor.test")
const CREATE = "monitors.monitor.create"

function show(routes: Record<string, StubHandler>, monitor?: Monitor) {
  const calls = stubFetch({ [action("core.host.list")]: ok({ hosts: fx.formHosts }), ...routes })
  const onReview = vi.fn()
  renderWithProviders(<MonitorForm monitor={monitor} hidden={false} onCancel={() => undefined} onReview={onReview} />)
  const inputs = (route: string) => calls.filter((c) => `${c.method} ${c.path}` === route).map((c) => (c.body as { input: unknown }).input)
  return { inputs, onReview, user: userEvent.setup() }
}

const box = (name: string) => screen.getByRole<HTMLInputElement>("textbox", { name })
const button = (name: string) => screen.getByRole("button", { name })
const picked = (name: string) => screen.getByRole("combobox", { name }).textContent
const said = () => within(screen.getByRole("dialog")).getByRole("status").textContent
const note = (field: HTMLElement) => document.getElementById(field.getAttribute("aria-describedby") ?? "")?.textContent

async function typeShop(user: ReturnType<typeof userEvent.setup>) {
  await user.type(await screen.findByRole("textbox", { name: "Address" }), "https://shop.example.com/health")
  await user.type(box("Text in the answer (optional)"), "ready")
  await user.click(screen.getByRole("checkbox", { name: "Follow redirects" }))
}
const typed = () => [box("Address").value, box("Name").value, box("Text in the answer (optional)").value, screen.getByRole("checkbox", { name: "Follow redirects" }).getAttribute("aria-checked")]
const SHOP = ["https://shop.example.com/health", "shop.example.com", "ready", "false"]

test("a test that fails, one that cannot run and what is refused keep what was typed", async () => {
  const tests = [
    ok(fx.tests.failed), ok(fx.tests.notRun), refused(503, "unavailable", "the controller is busy"), invalid("/checks/0/target", "the port must be a number from 1 to 65535"), ok(fx.tests.passed),
  ]
  const { user, onReview, inputs } = show({ [TEST]: () => tests.shift()!, [action(CREATE, "plan")]: () => plans.shift()! })
  const plans = [refused(409, "monitors.limit", "control-1 checks 200 monitors already"), invalid("/name", "another monitor has this name"), { body: makePlan(CREATE) }]
  await typeShop(user)
  for (const words of ["Failed: the server answered 503.", "The test could not run: web-1 is offline.", "The test could not run: the controller is busy"]) {
    await user.click(button("Test"))
    await waitFor(() => expect(said()).toBe(words))
    expect(typed()).toEqual(SHOP)
  }
  await user.click(button("Test"))
  await waitFor(() => expect([focusedName(), note(box("Address"))]).toEqual(["Address", "the port must be a number from 1 to 65535"]))
  await user.click(button("Test"))
  await waitFor(() => expect(said()).toBe(`Passed: 200 in 120 ms. The certificate ends on ${formatDay("2027-03-14T14:33:00Z", true)}.`))
  const check = { kind: "http", target: SHOP[0], timeoutSeconds: 10, expectStatus: "200-299", expectText: "ready", noRedirects: true }
  expect(inputs(TEST)[0]).toEqual({ placeId: "h-control-1", checks: [{ id: "test", ...check }] })

  await user.click(button("Review change"))
  expect((await screen.findByRole("alert")).textContent).toBe("control-1 checks 200 monitors already")
  await user.click(button("Review change"))
  await waitFor(() => expect([focusedName(), note(box("Name"))]).toEqual(["Name", "another monitor has this name"]))
  expect(typed()).toEqual(SHOP)
  await user.click(button("Review change"))
  await waitFor(() => expect(onReview).toHaveBeenCalledOnce())
  const input = { ...check, name: "shop.example.com", intervalSeconds: 60, downAfter: 3, upAfter: 2, severity: "critical", placeId: "h-control-1" }
  expect(onReview.mock.calls[0]![0]).toMatchObject({ title: "Add shop.example.com", input, done: "Monitor shop.example.com added" })
})

test("a refused field under Timing opens that section and has the focus", async () => {
  const { user } = show({ [action(CREATE, "plan")]: invalid("/timeoutSeconds", "1 to 30, and shorter than the interval") })
  await typeShop(user)
  expect(button("Timing").getAttribute("aria-expanded")).toBe("false")
  await user.click(button("Review change"))
  await waitFor(() => expect(focusedName()).toBe("Timeout"))
  expect([button("Timing").getAttribute("aria-expanded"), note(box("Timeout"))]).toEqual(["true", "1 to 30, and shorter than the interval"])
  // The section stays open while the mistake is corrected.
  await user.type(box("Timeout"), "{Backspace}{Backspace}5")
  expect([box("Timeout").value, focusedName(), note(box("Timeout"))]).toEqual(["5", "Timeout", "Seconds until a check has failed."])
})

test("an address gives the name and is sent as the DNS knows it, and a host says why it cannot check", async () => {
  const { user, inputs } = show({ [action(CREATE, "plan")]: { body: makePlan(CREATE) } })
  await user.type(await screen.findByRole("textbox", { name: "Address" }), "https://münchen.example.com/?token=1")
  expect([box("Name").value, note(box("Address"))]).toEqual(["m-nchen.example.com", "The change record keeps this address, for admins. Use one without a token."])
  await user.click(screen.getByRole("combobox", { name: "Checked from" }))
  expect(screen.getAllByRole("option").map((o) => [o.textContent, o.getAttribute("aria-disabled")])).toEqual([
    ["control-1", null], ["db-1", null], ["web-1", null], ["web-2", null], ["off-1: the monitors module is off", "true"], ["old-1: its agent does not know monitors; update it", "true"],
  ])
  await user.click(screen.getByRole("option", { name: "web-1" }))
  await user.click(screen.getByRole("combobox", { name: "Belongs to" }))
  await user.click(screen.getByRole("option", { name: "web-1" }))
  expect(note(screen.getByRole("combobox", { name: "Checked from" }))).toBe("When web-1 is down, this monitor is silent. Another host can check it.")
  await user.click(button("Review change"))
  await waitFor(() => expect(inputs(action(CREATE, "plan"))).toHaveLength(1))
  expect(inputs(action(CREATE, "plan"))[0]).toMatchObject({ target: "https://xn--mnchen-3ya.example.com/?token=1", name: "m-nchen.example.com", hostId: "h-web-1", placeId: "h-web-1" })
})

const UPDATE = "monitors.monitor.update"

test("an edit begins with what is stored and sends all of it", async () => {
  const { monitor, definition } = fx.pages.up.details
  const { user, inputs } = show({ [action("monitors.monitor.get")]: ok(fx.pages.up.details), [action(UPDATE, "plan")]: { body: makePlan(UPDATE) } }, monitor)
  const form = await screen.findByRole("dialog", { name: "Edit shop" })
  await waitFor(() => expect(focusedName()).toBe("Address"))
  expect([within(form).queryByRole("combobox", { name: "What to check" }), picked("Belongs to"), picked("Checked from")]).toEqual([null, "web-1", "control-1"])
  await user.click(button("Review change"))
  await waitFor(() => expect(inputs(action(UPDATE, "plan"))).toEqual([{ id: monitor.id, ...(JSON.parse(JSON.stringify(definition)) as object) }]))
})

test("an edit of a monitor whose host was deleted asks for another one", async () => {
  const { details } = fx.pages.deletedHost
  const { user, inputs } = show({ [action("monitors.monitor.get")]: ok(details) }, details.monitor)
  await screen.findByRole("textbox", { name: "Address" })
  await user.click(button("Review change"))
  await waitFor(() => expect([focusedName(), note(screen.getByRole("combobox", { name: "Checked from" }))]).toEqual(["Checked from", "Choose a host"]))
  expect(inputs(action(UPDATE, "plan"))).toEqual([])
})
