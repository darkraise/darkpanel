import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import { HOST_ID, mockApi } from "./fixtures"
import { escaping } from "./page-checks"
import * as m12 from "../src/modules/m12-fixtures"

// The Databases tab (spec UI-5, UX-1, UX-6, UX-9) by keyboard alone: an
// instance created and its password seen once, a user added with the code, a
// password reset and a database dropped; and no sideways scroll at each
// viewport.
const TAB = () => `http://127.0.0.1:${process.env.E2E_PORT}/hosts/${HOST_ID}/databases`
const VIEWPORTS = [
  { width: 375, height: 812 },
  { width: 768, height: 1024 },
  { width: 1440, height: 900 },
]
const STEP_UP = ["databases.user.create", "databases.user.reset-password"]
const PHRASE: Record<string, string> = { "databases.database.drop": "database" }

const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })
const actionOf = (route: Route) => /actions\/([^/]+)/.exec(route.request().url())![1]!

// tabTo presses Tab until target has focus, as a keyboard user reaches it.
async function tabTo(page: Page, target: Locator) {
  for (let i = 0; i < 80; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return
    await page.keyboard.press("Tab")
  }
  await expect(target).toBeFocused()
}

async function press(page: Page, target: Locator) {
  await expect(target).toBeEnabled()
  await tabTo(page, target)
  await page.keyboard.press("Enter")
}

async function open(page: Page, scope: true | "operate" | "read" = true) {
  const seen = { planned: [] as { action: string; input: Record<string, unknown> }[], confirmations: [] as unknown[], taken: 0, elevated: false, list: m12.instancesDefault }
  await mockApi(page, { signedIn: true, m12: scope })
  await page.route(/\/api\/v1\/events$/, (route) => route.fulfill({ status: 200, contentType: "text/event-stream", body: "retry: 200\n\n" }))
  await page.route(/\/actions\/databases\.instance\.list\/v1\/read$/, (route) => json(route, { output: seen.list }))
  await page.route(/\/actions\/databases\.[^/]+\/v1\/plan$/, (route) => {
    const action = actionOf(route)
    if (STEP_UP.includes(action) && !seen.elevated) return json(route, { type: "about:blank", title: "Step-up required", status: 403, detail: "Enter a fresh authenticator code", code: "auth.step_up_required" }, 403)
    const { input } = route.request().postDataJSON() as { input: Record<string, unknown> }
    seen.planned.push({ action, input })
    const phrase = PHRASE[action]
    return json(route, { planId: `plan-${action}`, hostId: HOST_ID, action, version: 1, inputHash: "sha256:fixture", diff: [{ op: phrase === undefined ? "+" : "-", text: action }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: phrase === undefined ? null : input[phrase] })
  })
  const changeOf = (action: string) => ({ id: `change-${action}`, hostId: HOST_ID, action, version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: "2026-12-13T09:00:00Z", updatedAt: "2026-12-13T09:00:00Z", revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null })
  await page.route(/\/actions\/databases\.[^/]+\/v1\/apply$/, (route) => {
    seen.confirmations.push((route.request().postDataJSON() as { confirmation?: string }).confirmation)
    return json(route, changeOf(actionOf(route)))
  })
  await page.route(/\/api\/v1\/changes\/change-databases\.[^/]+$/, (route) => json(route, changeOf(/change-(.*)$/.exec(route.request().url())![1]!)))
  await page.route(/\/api\/v1\/changes\/change-databases\.[^/]+\/output$/, (route) => {
    seen.taken++
    return json(route, { value: route.request().url().includes("instance.create") ? m12.instanceCreated : m12.userPassword })
  })
  await page.route(/\/api\/v1\/auth\/step-up$/, (route) => {
    seen.elevated = true
    return json(route, { elevatedUntil: "2099-01-01T00:00:00Z" })
  })
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(TAB())
  await expect(page.getByRole("table", { name: "Database instances" })).toBeVisible()
  return seen
}

test("create an instance by keyboard and see its password once", async ({ page }) => {
  const seen = await open(page)
  const add = page.getByRole("button", { name: "Add database instance" })
  await press(page, add)
  const form = page.getByRole("dialog", { name: "Add a database instance on web-1" })
  await expect(form.getByLabel("Name")).toBeFocused()
  await page.keyboard.type("app")
  await tabTo(page, form.getByLabel("First database"))
  await page.keyboard.type("app")
  await tabTo(page, form.getByLabel("Its owner"))
  await page.keyboard.type("app_owner")
  await tabTo(page, form.getByLabel("Loopback port (optional)"))
  await page.keyboard.type("15432")
  await expect(form.getByText("shop-db already uses port 15432")).toBeVisible()
  await page.keyboard.press("Backspace")
  await page.keyboard.type("3")
  await press(page, form.getByRole("button", { name: "Review change" }))
  await press(page, page.getByRole("dialog", { name: "Add the database instance app" }).getByRole("button", { name: "Apply" }))
  const password = page.getByRole("dialog", { name: /^Password for app_owner on / })
  await expect(password.getByLabel("Password", { exact: true })).toHaveValue(m12.instanceCreated.password)
  await expect(password.getByLabel("Connection string", { exact: true })).toHaveValue(m12.instanceCreated.connectionString)
  await expect(password.getByRole("group", { name: "Add to its Compose file" })).toContainText("networks: [default, darkpanel-data]")
  await press(page, password.getByRole("button", { name: "Done" }))
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(add, "the focus is back on the button that opened the form").toBeFocused()
  expect(seen.planned).toEqual([{ action: "databases.instance.create", input: { name: "app", engine: "postgres", major: "19", database: "app", owner: "app_owner", loopbackPort: 15433 } }])
  expect(seen.taken).toBe(1)
})

test("add a user, reset a password and drop a database by keyboard", async ({ page }) => {
  const seen = await open(page)
  const name = page.getByRole("button", { name: "shop-db", exact: true })
  await press(page, name)
  const sheet = page.getByRole("dialog", { name: "shop-db" })
  const add = sheet.getByRole("button", { name: "Add user" })
  await press(page, add)
  const form = page.getByRole("dialog", { name: "Add a user to shop-db" })
  await expect(form.getByLabel("Name")).toBeFocused()
  await page.keyboard.type("billing")
  await tabTo(page, form.getByRole("radio", { name: "Read-only" }))
  await page.keyboard.press("ArrowDown")
  await expect(form.getByRole("radio", { name: "Owner" })).toBeChecked()
  await press(page, form.getByRole("button", { name: "Review change" }))
  await expect(page.getByLabel("Authenticator code", { exact: true })).toBeFocused()
  await page.keyboard.type("123456")
  await page.keyboard.press("Enter")
  await press(page, page.getByRole("dialog", { name: "Add a user to shop-db" }).getByRole("button", { name: "Apply" }))
  await press(page, page.getByRole("dialog", { name: /^Password for billing on / }).getByRole("button", { name: "Done" }))
  await expect(add, "the focus is back in the sheet").toBeFocused()

  const reset = sheet.getByRole("button", { name: "Reset password of reporting" })
  await press(page, reset)
  await press(page, page.getByRole("dialog", { name: "Reset the password of reporting" }).getByRole("button", { name: "Apply" }))
  const password = page.getByRole("dialog", { name: /^Password for reporting on / })
  await expect(password.getByLabel("Password", { exact: true })).toHaveValue(m12.userPassword.password)
  await press(page, password.getByRole("button", { name: "Done" }))
  await expect(reset).toBeFocused()

  await press(page, sheet.getByRole("button", { name: "Drop database shop_staging" }))
  const drop = page.getByRole("dialog", { name: "Drop database shop_staging" })
  const phrase = drop.getByLabel("Type shop_staging to confirm")
  await expect(phrase).toBeVisible()
  await expect(drop.getByRole("button", { name: "Apply" })).toBeDisabled()
  await tabTo(page, phrase)
  await page.keyboard.type("shop_staging")
  await press(page, drop.getByRole("button", { name: "Apply" }))
  await expect(drop.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(drop).toBeHidden()
  await expect(sheet, "Escape closes the change dialog and not the sheet under it").toBeVisible()
  await page.keyboard.press("Escape")
  await expect(sheet).toBeHidden()
  await expect(name).toBeFocused()
  expect(seen.planned).toEqual([
    { action: "databases.user.create", input: { name: "shop-db", user: "billing", database: "shop", access: "owner" } },
    { action: "databases.user.reset-password", input: { name: "shop-db", user: "reporting" } },
    { action: "databases.database.drop", input: { name: "shop-db", database: "shop_staging" } },
  ])
  expect(seen.confirmations[2]).toBe("shop_staging")
  expect(seen.taken).toBe(2)
})

test("the focus stays in the sheet and on the page when what had it is gone", async ({ page }) => {
  const seen = await open(page)
  await press(page, page.getByRole("button", { name: "Actions for analytics" }))
  await expect(page.getByRole("menuitem", { name: "Stop" })).toBeFocused()
  await page.keyboard.press("End")
  await expect(page.getByRole("menuitem", { name: "Remove" })).toBeFocused()
  await page.keyboard.press("Enter")
  const form = page.getByRole("dialog", { name: "Remove instance analytics" })
  await press(page, form.getByRole("button", { name: "Review change" }))
  seen.list = { ...m12.instancesDefault, instances: m12.instancesDefault.instances.slice(0, 1) }
  await press(page, page.getByRole("dialog", { name: "Remove instance analytics" }).getByRole("button", { name: "Apply" }))
  await expect(page.getByTestId("change-done")).toBeVisible()
  await expect(page.getByRole("button", { name: "Actions for analytics", includeHidden: true })).toHaveCount(0)
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(page.getByRole("heading", { name: "Databases", exact: true })).toBeFocused()
})

for (const vp of VIEWPORTS) {
  test(`no sideways scroll at ${vp.width}`, async ({ page }) => {
    await open(page)
    await page.setViewportSize(vp)
    expect(await escaping(page)).toEqual([])
    await page.getByRole("button", { name: "shop-db", exact: true }).click()
    await expect(page.getByRole("table", { name: "Users" })).toBeVisible()
    expect(await page.getByRole("dialog").evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true)
  })
}
