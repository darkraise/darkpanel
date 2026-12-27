import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import type { Change, Plan } from "../src/api/types"
import * as fx from "../src/modules/monitors/fixtures"
import type { Monitor, MonitorList, Range } from "../src/modules/monitors/types"
import { mockApi } from "./fixtures"

// The monitors by keyboard alone: a first one added after a test, one paused,
// resumed and deleted from its page, one deleted from the list, one checked there,
// and two added from the suggestions. After each of these the focus is where the
// next key is expected.
const url = (path: string) => `http://127.0.0.1:${process.env.E2E_PORT}${path}`
const json = (route: Route, body: unknown) => route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) })

test.use({ viewport: { width: 1440, height: 900 }, timezoneId: "UTC" })

interface Input {
  id?: string
  ids?: string[]
  minutes?: number
  range?: Range
  checks?: { id: string }[]
  [setting: string]: unknown
}

interface Module {
  reads: Record<string, (input: Input) => unknown>
  // What each change does, and the name its plan asks for.
  changes?: Record<string, { apply: (input: Input) => void; confirmation?: string }>
}

const listOf = (list: Monitor[]): MonitorList => ({ ...fx.lists.empty, monitors: list })
// A toast stands in the page twice, once for screen readers.
const toast = (page: Page, title: string) => page.locator(".dr-toast-title", { hasText: title })
const later = <T>(answer: T) => new Promise<T>((resolve) => setTimeout(() => resolve(answer), 1000))

// serve answers for the module, and keeps what was planned.
async function serve(page: Page, { reads, changes = {} }: Module): Promise<{ action: string; input: Input }[]> {
  const planned: { action: string; input: Input }[] = []
  const done = new Map<string, Change>()
  await page.clock.setFixedTime(fx.monitorsNow)
  await mockApi(page, { signedIn: true })
  await page.route(/\/api\/v1\/events$/, (route) => route.fulfill({ status: 200, contentType: "text/event-stream", body: "retry: 200\n\n" }))
  await page.route(/\/api\/v1\/changes\/change-\d+$/, (route) => json(route, done.get(new URL(route.request().url()).pathname.split("/").pop()!)))
  await page.route(/\/actions\/core\.host\.list\/v1\/read$/, (route) => json(route, { output: { hosts: fx.formHosts } }))
  await page.route(/\/actions\/monitors\.[a-z.]+\/v1\/(read|plan|apply)$/, async (route) => {
    const [, action = "", op = ""] = /\/actions\/([a-z.]+)\/v1\/(\w+)$/.exec(new URL(route.request().url()).pathname) ?? []
    const { input = {} } = route.request().postDataJSON() as { input?: Input }
    if (op === "read") return json(route, { output: await reads[action]!(input) })
    if (op === "plan") {
      planned.push({ action, input })
      const plan: Plan = {
        planId: `plan-${planned.length}`, hostId: null, action, version: 1, inputHash: "sha256:fixture", diff: [{ op: "+", text: `${action} in a line` }], guards: [],
        expiresAt: "2099-01-01T00:00:00Z", confirmation: changes[action]!.confirmation ?? null,
      }
      return json(route, plan)
    }
    changes[action]!.apply(planned[planned.length - 1]!.input)
    const change: Change = {
      id: `change-${done.size + 1}`, hostId: null, action, version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: fx.monitorsNow, updatedAt: fx.monitorsNow,
      revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null,
    }
    done.set(change.id, change)
    return json(route, change)
  })
  return planned
}

// tabTo presses Tab until target has the focus, as somebody without a mouse does.
async function tabTo(page: Page, target: Locator) {
  for (let i = 0; i < 80; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return
    await page.keyboard.press("Tab")
  }
  await expect(target).toBeFocused()
}

async function press(page: Page, target: Locator) {
  await tabTo(page, target)
  await page.keyboard.press("Enter")
}

// choose opens a row's menu and takes one of its items.
async function choose(page: Page, menu: Locator, item: string) {
  await press(page, menu)
  await expect(page.getByRole("menuitem").first()).toBeFocused()
  for (let i = 0; i < 5 && !(await page.getByRole("menuitem", { name: item, exact: true }).evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("ArrowDown")
  await page.keyboard.press("Enter")
}

// apply reads the plan in the dialog with this title, applies it and closes it, once
// what goes is gone from the page behind it.
async function apply(page: Page, title: string, goes?: string) {
  const dialog = page.getByRole("dialog", { name: title })
  const button = dialog.getByRole("button", { name: /^(Apply|Delete)$/ })
  await expect(button).toBeEnabled()
  await press(page, button)
  await expect(dialog.getByTestId("change-done")).toBeVisible()
  if (goes !== undefined) await expect(page.getByRole("button", { name: goes, includeHidden: true })).toHaveCount(0)
  await page.keyboard.press("Escape")
  await expect(dialog).toBeHidden()
}

test("the first monitor is tested and added", async ({ page }) => {
  const added: Monitor = { ...fx.pages.waiting.details.monitor, id: "m-new", name: "shop.example.com", address: "https://shop.example.com" }
  let list: Monitor[] = []
  const planned = await serve(page, {
    reads: { "monitors.monitor.list": () => listOf(list), "monitors.monitor.test": () => later(fx.tests.passed) },
    changes: { "monitors.monitor.create": { apply: () => void (list = [added]) } },
  })
  await page.goto(url("/monitors"))
  await expect(page.getByText("No monitors yet")).toBeVisible()
  await press(page, page.getByRole("button", { name: "Add monitor" }))
  const form = page.getByRole("dialog", { name: "Add monitor" })
  await expect(form.getByRole("combobox", { name: "What to check" })).toBeFocused()
  await page.keyboard.press("Tab")
  await expect(form.getByRole("textbox", { name: "Address" })).toBeFocused()
  await page.keyboard.type("https://shop.example.com")
  await expect(form.getByRole("textbox", { name: "Name" })).toHaveValue("shop.example.com")
  await press(page, form.getByRole("button", { name: "Test" }))
  await expect(form.getByRole("status")).toHaveText("Testing from control-1…")
  await expect(form.getByRole("status")).toHaveText("Passed: 200 in 120 ms. The certificate ends on Mar 14, 2027.")
  await press(page, form.getByRole("button", { name: "Review change" }))
  await apply(page, "Add shop.example.com")

  await expect(form).toBeHidden()
  await expect(toast(page, "Monitor shop.example.com added")).toBeVisible()
  const row = page.getByRole("row", { name: /shop\.example\.com/ })
  await expect(row).toContainText("Waiting")
  await expect(page.getByRole("button", { name: "Add monitor" })).toBeFocused()
  list = [{ ...added, state: "up", detail: "", last: { at: fx.monitorsNow, passed: true, detail: "", ms: 120, status: 200 } }]
  await expect(row).toContainText("Up", { timeout: 20_000 })
  expect(planned).toEqual([
    {
      action: "monitors.monitor.create",
      input: {
        kind: "http", target: "https://shop.example.com", name: "shop.example.com", expectStatus: "200-299", intervalSeconds: 60, timeoutSeconds: 10, downAfter: 3, upAfter: 2, severity: "critical",
        placeId: "h-control-1",
      },
    },
  ])
})

test("a monitor is paused, resumed and deleted from its page", async ({ page }) => {
  const { details, events } = fx.pages.up
  let monitor: Monitor = details.monitor
  let list = [monitor]
  const planned = await serve(page, {
    reads: {
      "monitors.monitor.list": () => listOf(list),
      "monitors.monitor.get": () => ({ ...details, monitor }),
      "monitors.monitor.events": () => events,
      "monitors.monitor.history": ({ range }) => fx.historyOf(range!, monitor),
    },
    changes: {
      "monitors.monitor.pause": { apply: () => void (monitor = { ...monitor, state: "paused", pausedUntil: "2026-12-22T15:33:00Z" }) },
      "monitors.monitor.resume": { apply: () => void (monitor = { ...monitor, state: "waiting", detail: "the first check runs now", pausedUntil: null }) },
      "monitors.monitor.delete": { apply: () => void (list = []), confirmation: "shop" },
    },
  })
  await page.goto(url(`/monitors/${monitor.id}`))
  await expect(page.getByRole("heading", { level: 1, name: "shop" })).toBeVisible()
  const menu = page.getByRole("button", { name: "Actions for shop" })

  await choose(page, menu, "Pause")
  const form = page.getByRole("dialog", { name: "Pause shop" })
  await expect(form.getByRole("radio", { name: "Until I resume it" })).toBeFocused()
  await page.keyboard.press("ArrowDown")
  await expect(form.getByRole("radio", { name: "1 hour" })).toBeChecked()
  await press(page, form.getByRole("button", { name: "Review change" }))
  await apply(page, "Pause shop")
  await expect(page.getByText("Paused until 15:33")).toBeVisible()
  await expect(menu).toBeFocused()

  await press(page, page.getByRole("button", { name: "Resume", exact: true }))
  await apply(page, "Resume shop")
  await expect(page.getByRole("button", { name: "Check now" })).toBeFocused()

  await choose(page, menu, "Delete")
  const dialog = page.getByRole("dialog", { name: "Delete shop" })
  await tabTo(page, dialog.getByLabel("Type shop to confirm"))
  await page.keyboard.type("shop")
  await press(page, dialog.getByRole("button", { name: "Delete" }))
  await expect(toast(page, "Monitor shop deleted")).toBeVisible()
  await expect(page).toHaveURL(url("/monitors"))
  await expect(page.getByText("No monitors yet")).toBeVisible()
  const { id } = details.monitor
  expect(planned).toEqual([
    { action: "monitors.monitor.pause", input: { ids: [id], minutes: 60 } },
    { action: "monitors.monitor.resume", input: { ids: [id] } },
    { action: "monitors.monitor.delete", input: { id } },
  ])
})

test("a form that is left gives the focus back, and a row that goes gives it to Add monitor", async ({ page }) => {
  const { details } = fx.pages.due
  let list = [details.monitor, fx.pages.up.details.monitor]
  await serve(page, {
    reads: { "monitors.monitor.list": () => listOf(list), "monitors.monitor.get": () => details },
    changes: { "monitors.monitor.delete": { apply: ({ id }) => void (list = list.filter((m) => m.id !== id)), confirmation: "mail" } },
  })
  await page.goto(url("/monitors"))
  const menu = page.getByRole("button", { name: "Actions for mail" })
  await choose(page, menu, "Edit")
  const form = page.getByRole("dialog", { name: "Edit mail" })
  await expect(form.getByRole("textbox", { name: "Address" })).toBeFocused()
  await page.keyboard.press("Escape")
  await expect(form).toBeHidden()
  await expect(menu).toBeFocused()

  await choose(page, menu, "Delete")
  const dialog = page.getByRole("dialog", { name: "Delete mail" })
  await tabTo(page, dialog.getByLabel("Type mail to confirm"))
  await page.keyboard.type("mail")
  await apply(page, "Delete mail", "Actions for mail")
  await expect(menu).toHaveCount(0)
  await expect(page.getByRole("button", { name: "Add monitor" })).toBeFocused()
})

test("a check that takes its row out of the list gives the focus to the list", async ({ page }) => {
  const { monitor } = fx.checks.recovered
  let list = fx.lists.default
  await serve(page, {
    reads: {
      "monitors.monitor.list": () => list,
      "monitors.monitor.check": () => {
        list = { ...list, monitors: list.monitors.map((m) => (m.id === monitor.id ? monitor : m)) }
        return { results: [fx.checks.recovered] }
      },
    },
  })
  await page.goto(url("/monitors?state=down"))
  const menu = page.getByRole("button", { name: `Actions for ${monitor.name}` })
  await choose(page, menu, "Check now")
  await expect(menu).toHaveCount(0)
  await expect(page.getByRole("region", { name: "Monitor list" })).toBeFocused()
})

test("two suggestions are tested and added", async ({ page }) => {
  let list: Monitor[] = []
  const names = ["git.example.com", "photos.example.com"]
  const planned = await serve(page, {
    reads: {
      "monitors.monitor.list": () => listOf(list),
      "monitors.suggestion.list": () => later(fx.suggestions.notes),
      "monitors.monitor.test": ({ checks }) => later(fx.testsOf(checks!.map((c) => c.id))),
    },
    changes: { "monitors.suggestion.add": { apply: () => void (list = names.map((name) => ({ ...fx.pages.waiting.details.monitor, id: `m-${name}`, name }))) } },
  })
  await page.goto(url("/monitors"))
  await expect(page.getByText("No monitors yet")).toBeVisible()
  const suggest = page.getByRole("button", { name: "Suggest monitors" })
  await press(page, suggest)
  await expect(page.getByText("Asking your hosts…")).toBeVisible()
  const dialog = page.getByRole("dialog", { name: "Suggest monitors" })
  await expect(dialog.getByRole("combobox", { name: "Checked from" })).toBeFocused()
  for (const name of names) {
    const box = dialog.getByRole("checkbox", { name })
    await expect(box).not.toBeChecked()
    await tabTo(page, box)
    await page.keyboard.press("Space")
    await expect(box).toBeChecked()
  }
  const test = dialog.getByRole("button", { name: "Test selected" })
  await press(page, test)
  await expect(dialog.getByRole("status")).toHaveText("Testing 2 names from control-1…")
  await expect(dialog.getByRole("row", { name: names[0] })).toContainText("200 in 80 ms")
  await expect(dialog.getByRole("row", { name: names[1] })).toContainText("The server answered 404")
  await expect(dialog.getByRole("status")).toHaveText("1 of 2 passed.")
  await expect(test).toBeFocused()
  await press(page, dialog.getByRole("button", { name: "Add 2 monitors" }))
  await apply(page, "Add 2 monitors")

  await expect(dialog).toBeHidden()
  await expect(toast(page, "2 monitors added")).toBeVisible()
  for (const name of names) await expect(page.getByRole("link", { name, exact: true })).toBeVisible()
  await expect(suggest).toBeFocused()
  expect(planned.map(({ action, input }) => [action, (input.monitors as { name: string }[]).map((m) => m.name)])).toEqual([["monitors.suggestion.add", names]])
})
