import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import { HOST_ID, mockApi } from "./fixtures"
import * as m12 from "../src/modules/m12-fixtures"

// The restore dialog (spec UI-4, UX-5) by keyboard alone: a copy, whose dialog
// is closed while it runs, a restore in place with the code and the typed
// plan's name, and one of a database that is refused for want of superuser
// rights and gets them.
const TAB = () => `http://127.0.0.1:${process.env.E2E_PORT}/hosts/${HOST_ID}/backups`

const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })
const changeOf = (action: string, over: object) => ({ id: `change-${action}`, hostId: HOST_ID, action, version: 1, class: "compensable", state: "applying", actor: "user:admin", createdAt: "2026-12-13T09:00:00Z", updatedAt: "2026-12-13T09:00:00Z", revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null, ...over })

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

// open shows the tab; the restores planned and how the applied one ends are
// kept in what it returns.
async function open(page: Page) {
  const seen = { planned: [] as unknown[], confirmations: [] as unknown[], elevated: false, over: {} as object, needsSuperuser: false }
  await mockApi(page, { signedIn: true, m12: true })
  await page.route(/\/api\/v1\/events$/, (route) => route.fulfill({ status: 200, contentType: "text/event-stream", body: `retry: 200\nevent: change\ndata: ${JSON.stringify({ changeId: "change-backups.restore.copy", action: "backups.restore.copy", state: "completed" })}\n\n` }))
  await page.route(/\/actions\/backups\.restore\.(copy|inplace)\/v1\/plan$/, (route) => {
    const action = /actions\/([^/]+)/.exec(route.request().url())![1]!
    const inplace = action === "backups.restore.inplace"
    if (inplace && !seen.elevated) return json(route, { type: "about:blank", title: "Step-up required", status: 403, detail: "Enter a fresh authenticator code", code: "auth.step_up_required" }, 403)
    const { input } = route.request().postDataJSON() as { input: { superuser?: boolean } }
    seen.planned.push(input)
    if (seen.needsSuperuser && input.superuser !== true) return json(route, m12.restoreRefusals.superuser, m12.restoreRefusals.superuser.status)
    return json(route, { planId: `plan-${action}`, hostId: HOST_ID, action, version: 1, inputHash: "sha256:fixture", diff: [{ op: inplace ? "~" : "+", text: action }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: inplace ? "nightly-files" : null })
  })
  await page.route(/\/actions\/backups\.restore\.(copy|inplace)\/v1\/apply$/, (route) => {
    seen.confirmations.push((route.request().postDataJSON() as { confirmation?: string }).confirmation)
    return json(route, changeOf(/actions\/([^/]+)/.exec(route.request().url())![1]!, {}), 202)
  })
  await page.route(/\/api\/v1\/changes\/change-backups\.restore\.(copy|inplace)$/, (route) => json(route, changeOf(/change-(.*)$/.exec(route.request().url())![1]!, seen.over)))
  await page.route(/\/api\/v1\/auth\/step-up$/, (route) => {
    seen.elevated = true
    return json(route, { elevatedUntil: "2099-01-01T00:00:00Z" })
  })
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(TAB())
  return seen
}

test("restore a copy by keyboard and close its dialog while it runs", async ({ page }) => {
  const seen = await open(page)
  const opener = page.getByRole("button", { name: "Restore snapshot a81d33e0" })
  await expect(opener).toBeVisible()
  await press(page, opener)
  const form = page.getByRole("dialog", { name: "Restore a snapshot" })
  await expect(form.getByRole("radio", { name: "Restore a copy" })).toBeChecked()
  await tabTo(page, form.getByLabel("Paths to restore"))
  await page.keyboard.type("/srv/www/shop/config")
  await press(page, form.getByRole("button", { name: "Review change" }))
  await press(page, page.getByRole("dialog", { name: "Restore a copy" }).getByRole("button", { name: "Apply" }))
  const running = page.getByRole("dialog", { name: "Restoring a copy" })
  await expect(running.getByRole("status")).toHaveText("Restoring")
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(opener, "the focus is back on the button that opened the dialog").toBeFocused()
  expect(seen.planned).toEqual([{ repo: "dst-01", snapshot: "a81d33e0f2c4", paths: ["/srv/www/shop/config"] }])

  seen.over = { state: "completed", output: m12.restoreCopyResult }
  await expect(page.locator(".dr-toast-title")).toHaveText("Restored a copy", { timeout: 15_000 })
  await expect(page.getByText(m12.restoreCopyResult.path).first()).toBeVisible()
})

test("restore in place by keyboard, with the code and the plan's name", async ({ page }) => {
  const seen = await open(page)
  const opener = page.getByRole("button", { name: "Restore snapshot a81d33e0" })
  await expect(opener).toBeVisible()
  await press(page, opener)
  const form = page.getByRole("dialog", { name: "Restore a snapshot" })
  await tabTo(page, form.getByRole("radio", { name: "Restore a copy" }))
  await page.keyboard.press("ArrowRight")
  await expect(form.getByRole("radio", { name: "Restore in place" })).toBeChecked()
  await expect(form.getByText("These files are overwritten")).toBeVisible()
  await expect(form.getByText("It cannot be undone: that snapshot is the way back.")).toBeVisible()
  await press(page, form.getByRole("button", { name: "Review change" }))
  await expect(page.getByLabel("Authenticator code", { exact: true })).toBeFocused()
  await page.keyboard.type("123456")
  await page.keyboard.press("Enter")
  const change = page.getByRole("dialog", { name: "Restore in place" })
  const phrase = change.getByLabel("Type nightly-files to confirm")
  await expect(phrase).toBeVisible()
  await expect(change.getByRole("button", { name: "Restore" })).toBeDisabled()
  await tabTo(page, phrase)
  await page.keyboard.type("nightly-files")
  seen.over = { state: "completed", output: m12.restoreInplaceResult }
  await press(page, change.getByRole("button", { name: "Restore" }))
  const result = page.getByRole("dialog", { name: "Restored in place" })
  await expect(result.getByText("Pre-restore snapshot 9e7b1c04 holds the replaced files.")).toBeVisible()
  await press(page, result.getByRole("button", { name: "Done" }))
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(opener).toBeFocused()
  expect(seen.planned).toEqual([{ repo: "dst-01", snapshot: "a81d33e0f2c4", kind: "files" }])
  expect(seen.confirmations).toEqual(["nightly-files"])
})

test("restore a database that needs superuser rights by keyboard", async ({ page }) => {
  const seen = await open(page)
  seen.needsSuperuser = true
  const opener = page.getByRole("button", { name: "Restore snapshot 4f9c2a1b" })
  await expect(opener).toBeVisible()
  await press(page, opener)
  const form = page.getByRole("dialog", { name: "Restore a snapshot" })
  const box = form.getByRole("checkbox", { name: "Restore with superuser rights" })
  await tabTo(page, form.getByRole("radio", { name: "Restore a copy" }))
  await page.keyboard.press("ArrowRight")
  await page.keyboard.press("ArrowRight")
  await expect(form.getByRole("radio", { name: "Restore in place" })).toBeChecked()
  await expect(box).toHaveCount(0)
  await press(page, form.getByRole("button", { name: "Review change" }))
  await expect(page.getByLabel("Authenticator code", { exact: true })).toBeFocused()
  await page.keyboard.type("123456")
  await page.keyboard.press("Enter")

  await expect(form.getByRole("alert").filter({ hasText: "This dump needs superuser rights" })).toContainText("may not load 2 of its objects.")
  await expect(form.getByRole("button", { name: "Review change" })).toBeFocused()
  const list = form.getByRole("region", { name: "Objects that need superuser rights" })
  await page.keyboard.press("Shift+Tab")
  await page.keyboard.press("Shift+Tab")
  await expect(box).toBeFocused()
  await page.keyboard.press("Shift+Tab")
  await expect(list).toBeFocused()
  await expect(list.getByRole("listitem")).toHaveText(["TABLE public.audit: belongs to postgres", "EXTENSION pg_stat_statements: only the superuser can create it"])
  await page.keyboard.press("Tab")
  await page.keyboard.press("Space")
  await expect(box).toBeChecked()
  await expect(box).toHaveAccessibleDescription(/^Every statement of the dump then runs as the superuser of shop-db\. Whoever made the dump/)

  await press(page, form.getByRole("button", { name: "Review change" }))
  const change = page.getByRole("dialog", { name: "Restore in place" })
  await tabTo(page, change.getByLabel("Type nightly-files to confirm"))
  await page.keyboard.type("nightly-files")
  seen.over = { state: "completed", output: m12.restoreEmptyViewsResult }
  await press(page, change.getByRole("button", { name: "Restore" }))
  const result = page.getByRole("dialog", { name: "Restored in place" })
  await expect(result.getByText("These materialized views are empty, because their query failed: public.monthly_sales, reports.stock.")).toBeVisible()
  await press(page, result.getByRole("button", { name: "Done" }))
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(opener).toBeFocused()
  const asked = { repo: "dst-01", snapshot: "4f9c2a1b7d55", kind: "database" }
  expect(seen.planned).toEqual([asked, { ...asked, superuser: true }])
})
