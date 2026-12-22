import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import { HOST_ID, mockApi } from "./fixtures"
import * as m12 from "../src/modules/m12-fixtures"

// The Backups tab (spec UI-2, UX-1, UX-4, UX-10): a plan run now and a failed
// run's error opened by keyboard alone, a snapshot browsed and left with Back,
// and no sideways scroll at each viewport.
const TAB = () => `http://127.0.0.1:${process.env.E2E_PORT}/hosts/${HOST_ID}/backups`
const VIEWPORTS = [
  { width: 375, height: 812 },
  { width: 768, height: 1024 },
  { width: 1440, height: 900 },
]

const json = (route: Route, body: unknown) => route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) })

async function open(page: Page, scope: true | "operate" | "read") {
  await mockApi(page, { signedIn: true, m12: scope })
  await page.route(/\/api\/v1\/events$/, (route) => route.fulfill({ status: 200, contentType: "text/event-stream", body: "retry: 200\n\n" }))
}

// tabTo presses Tab until target has focus, as a keyboard user reaches it.
async function tabTo(page: Page, target: Locator) {
  for (let i = 0; i < 60; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return
    await page.keyboard.press("Tab")
  }
  await expect(target).toBeFocused()
}

test("run a plan now and open a failed run's error by keyboard", async ({ page }) => {
  await open(page, "operate")
  let plans = m12.plansDefault
  await page.route(/\/actions\/backups\.plan\.list\/v1\/read$/, (route) => json(route, { output: { plans } }))
  await page.route(/\/actions\/backups\.run\.list\/v1\/read$/, (route) => {
    const { plan } = (route.request().postDataJSON() as { input: { plan: string } }).input
    return json(route, { output: { runs: m12.runsDefault.filter((r) => r.plan === plan), cursor: "", module: "on", plans: [] } })
  })
  const planned: unknown[] = []
  await page.route(/\/actions\/backups\.plan\.run\/v1\/plan$/, async (route) => {
    planned.push(route.request().postDataJSON())
    await json(route, { planId: "plan-run", hostId: HOST_ID, action: "backups.plan.run", version: 1, inputHash: "sha256:fixture", diff: [{ op: "~", text: "start darkpanel-backup-nightly-files.service" }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null })
  })
  await page.route(/\/actions\/backups\.plan\.run\/v1\/apply$/, async (route) => {
    plans = m12.plansRunning
    await json(route, { id: "change-run", hostId: HOST_ID, action: "backups.plan.run", version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: "2026-12-13T09:00:00Z", updatedAt: "2026-12-13T09:00:00Z", revertDeadline: null, output: { slug: "nightly-files" }, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null })
  })

  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(TAB())
  const row = page.getByRole("row", { name: /nightly-files.*Daily/ })
  const run = page.getByRole("button", { name: "Run now: nightly-files" })
  await expect(run).toBeVisible()
  await tabTo(page, run)
  await page.keyboard.press("Enter")
  const change = page.getByRole("dialog", { name: "Run nightly-files now" })
  const apply = change.getByRole("button", { name: "Apply" })
  await expect(apply).toBeEnabled()
  await tabTo(page, apply)
  await page.keyboard.press("Enter")
  await expect(change.getByTestId("change-done")).toBeVisible()
  await expect(page.locator(".dr-toast-title")).toHaveText("Started")
  expect(planned).toEqual([{ input: { slug: "nightly-files" } }])
  await page.keyboard.press("Escape")
  await expect(change).toBeHidden()
  await expect(row.getByText("Running")).toBeVisible()
  await expect(run, "the focus stays on the button of the plan that runs now").toBeFocused()

  plans = m12.plansDefault.map((p, i) => (i === 0 ? { ...p, lastRunState: "partial" as const, lastRunAt: "2026-12-13T09:01:00Z" } : p))
  await expect(row.getByText("Partial")).toBeVisible({ timeout: 15_000 })

  const view = page.getByRole("button", { name: "View runs of databases" })
  await tabTo(page, view)
  await page.keyboard.press("Enter")
  const runs = page.getByRole("region", { name: "Runs of databases" })
  await expect(runs).toBeFocused()
  await expect(runs.getByText("The run failed: backups.no_space")).toBeVisible()
  await expect(runs.getByText("pg_dump: could not write to output: no space left on device")).toBeVisible()
  await page.keyboard.press("Tab")
  await expect(runs.getByRole("button", { name: "Close runs" })).toBeFocused()
  await page.keyboard.press("Enter")
  await expect(view).toBeFocused()
})

test("browse a snapshot and come back", async ({ page }) => {
  await open(page, "read")
  await page.route(/\/actions\/backups\.snapshot\.ls\/v1\/read$/, (route) => {
    const { path } = (route.request().postDataJSON() as { input: { path: string } }).input
    return json(route, { output: path === "/" ? { path, entries: [{ name: "srv", type: "dir", size: 0, mtime: "2026-12-01T00:00:00Z" }] } : { ...m12.snapshotLs, path } })
  })
  await page.goto(TAB())
  await page.getByRole("link", { name: "Browse snapshot a81d33e0" }).click()
  await expect(page.getByRole("heading", { name: "Snapshot a81d33e0" })).toBeVisible()
  await page.getByRole("link", { name: "srv/" }).click()
  await expect(page.getByText("docker-compose.yml")).toBeVisible()
  await page.goBack()
  await expect(page.getByRole("link", { name: "srv/" })).toBeVisible()
  await page.goBack()
  await expect(page.getByRole("table", { name: "Snapshots" })).toBeVisible()
})

for (const vp of VIEWPORTS) {
  test(`no sideways scroll at ${vp.width}`, async ({ page }) => {
    await open(page, true)
    await page.setViewportSize(vp)
    await page.goto(TAB())
    await expect(page.getByRole("table", { name: "Snapshots" })).toBeVisible()
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  })
}
