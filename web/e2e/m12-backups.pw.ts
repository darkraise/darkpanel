import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import { HOST_ID, mockApi } from "./fixtures"
import { escaping } from "./page-checks"
import * as m12 from "../src/modules/m12-fixtures"

// The Backups tab (spec UI-2, UI-3, UX-1, UX-3, UX-4, UX-10): a repository set
// up, or set up again, a plan added and run, and a failed run's error opened by
// keyboard alone, a snapshot browsed and left with Back, and no sideways scroll
// at each viewport.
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

const planOf = (action: string, hostId: string | null, text: string) => ({ planId: `plan-${action}`, hostId, action, version: 1, inputHash: "sha256:fixture", diff: [{ op: "+", text }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null })
const changeOf = (action: string, hostId: string | null, over: object) => ({ id: `change-${action}`, hostId, action, version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: "2026-12-13T09:00:00Z", updatedAt: "2026-12-13T09:00:00Z", revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null, ...over })

test("set up a repository, keep its kit, add a plan and run it by keyboard", async ({ page }) => {
  await open(page, true)
  let repos: typeof m12.reposDefault = []
  let plans: typeof m12.plansDefault = []
  const planned: Record<string, unknown> = {}
  let taken = 0
  await page.route(/\/actions\/backups\.repo\.list\/v1\/read$/, (route) => json(route, { output: { repos } }))
  await page.route(/\/actions\/backups\.destination\.list\/v1\/read$/, (route) => json(route, { output: { destinations: m12.destinationsDefault.map((d) => (repos.length === 0 ? { ...d, hosts: d.hosts.filter((h) => h !== "web-1"), outOfDate: [] } : d)) } }))
  await page.route(/\/actions\/backups\.plan\.list\/v1\/read$/, (route) => json(route, { output: { plans } }))
  await page.route(/\/resources\/docker\/containers$/, (route) => json(route, { containers: ["shop-web-1", "shop-worker-1"].map((name) => ({ name, state: "running" })) }))
  await page.route(/\/actions\/backups\.(repo\.init|plan\.create|plan\.run)\/v1\/plan$/, (route) => {
    const action = /actions\/([^/]+)/.exec(route.request().url())![1]!
    planned[action] = (route.request().postDataJSON() as { input: unknown }).input
    return json(route, planOf(action, action === "backups.repo.init" ? null : HOST_ID, action))
  })
  await page.route(/\/actions\/backups\.repo\.init\/v1\/apply$/, (route) => json(route, changeOf("backups.repo.init", null, { class: "composite", state: "applying" })))
  await page.route(/\/api\/v1\/changes\/change-backups\.repo\.init$/, (route) => {
    repos = m12.reposDefault
    return json(route, changeOf("backups.repo.init", null, { class: "composite" }))
  })
  await page.route(/\/api\/v1\/changes\/change-backups\.repo\.init\/steps$/, (route) => json(route, { steps: [] }))
  await page.route(/\/api\/v1\/changes\/change-backups\.repo\.init\/output$/, (route) => {
    taken++
    return json(route, { value: m12.recoveryKit })
  })
  await page.route(/\/actions\/backups\.plan\.create\/v1\/apply$/, (route) => {
    plans = [{ ...m12.plansDefault[0]!, slug: "etc-daily", lastRunState: undefined, lastRunAt: "" }]
    return json(route, changeOf("backups.plan.create", HOST_ID, {}))
  })
  await page.route(/\/actions\/backups\.plan\.run\/v1\/apply$/, (route) => {
    plans = plans.map((p) => ({ ...p, running: true }))
    return json(route, changeOf("backups.plan.run", HOST_ID, {}))
  })
  await page.route(/\/api\/v1\/changes\/change-backups\.plan\.(create|run)$/, (route) => json(route, changeOf(/change-(.*)$/.exec(route.request().url())![1]!, HOST_ID, {})))

  const press = async (target: Locator) => {
    await expect(target).toBeEnabled()
    await tabTo(page, target)
    await page.keyboard.press("Enter")
  }
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(TAB())
  await press(page.getByRole("button", { name: "Set up a repository" }))
  const setup = page.getByRole("dialog", { name: "Set up a repository on web-1" })
  await expect(setup.getByText(m12.reposDefault[0]!.location!)).toBeVisible()
  await press(setup.getByRole("button", { name: "Review change" }))
  await press(page.getByRole("button", { name: "Apply" }))
  const kit = page.getByRole("dialog", { name: "Recovery kit of web-1" })
  await expect(kit.getByLabel("Password", { exact: true })).toHaveValue(m12.recoveryKit.password)
  const saved = page.waitForEvent("download")
  await press(kit.getByRole("button", { name: "Download" }))
  expect((await saved).suggestedFilename()).toBe("web-1-recovery-kit.txt")
  await press(kit.getByRole("button", { name: "Done" }))
  await expect(kit).toBeHidden()
  expect(taken).toBe(1)

  await press(page.getByRole("button", { name: "Add plan" }))
  const form = page.getByRole("dialog", { name: "Add a backup plan on web-1" })
  await tabTo(page, form.getByLabel("Name"))
  await page.keyboard.type("etc-daily")
  await tabTo(page, form.getByLabel("Paths"))
  await page.keyboard.type("/etc")
  await tabTo(page, form.getByRole("checkbox", { name: "shop_uploads" }))
  await page.keyboard.press("Space")
  await page.keyboard.press("Tab")
  await expect(form.getByRole("switch", { name: /shop_uploads/ })).toBeFocused()
  await page.keyboard.press("Space")
  await expect(form.getByText("Stops shop-web-1 and shop-worker-1 for the read, then starts them again.")).toBeVisible()
  await expect(form.getByText(/^Next runs:/)).toBeVisible()
  await press(form.getByRole("button", { name: "Review change" }))
  await press(page.getByRole("button", { name: "Apply" }))
  await expect(page.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)

  const run = page.getByRole("button", { name: "Run now: etc-daily" })
  await press(run)
  await press(page.getByRole("dialog").getByRole("button", { name: "Apply" }))
  await expect(page.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByRole("row", { name: /etc-daily/ }).getByText("Running")).toBeVisible()
  expect(planned["backups.repo.init"]).toEqual({ hostId: HOST_ID, destination: "dst-01" })
  expect(planned["backups.plan.create"]).toMatchObject({ slug: "etc-daily", repo: "dst-01", sources: { paths: ["/etc"], volumes: [{ name: "shop_uploads", stopContainers: true }], instances: [] } })
  expect(planned["backups.plan.run"]).toEqual({ slug: "etc-daily" })
})

test("set a repository up again from the destinations page by keyboard, with the kit's password and a code", async ({ page }) => {
  await open(page, true)
  let destinations = m12.destinationsRestored
  let elevated = false
  const planned: unknown[] = []
  const other: string[] = []
  await page.route(/\/actions\/backups\.destination\.list\/v1\/read$/, (route) => json(route, { output: { destinations } }))
  await page.route(/\/actions\/backups\.repo\.(init|forget)\/v1\//, (route) => {
    other.push(route.request().url())
    return route.abort()
  })
  await page.route(/\/api\/v1\/auth\/step-up$/, (route) => {
    elevated = (route.request().postDataJSON() as { code: string }).code === "123456"
    return route.fulfill({ status: 204 })
  })
  await page.route(/\/actions\/backups\.repo\.adopt\/v1\/plan$/, (route) => {
    if (!elevated) return route.fulfill({ status: 403, contentType: "application/problem+json", body: JSON.stringify({ type: "about:blank", title: "Step-up required", status: 403, detail: "enter an authenticator code to continue", code: "auth.step_up_required" }) })
    const { input } = route.request().postDataJSON() as { input: { location?: string } }
    planned.push(input)
    if (input.location === undefined) {
      return route.fulfill({ status: 422, contentType: "application/problem+json", body: JSON.stringify({ type: "about:blank", title: "Invalid input", status: 422, code: "request.invalid_input", detail: "the repository input is invalid", errors: [{ path: "/location", message: m12.locationRefusal }] }) })
    }
    return json(route, planOf("backups.repo.adopt", null, "the controller holds the pasted password of the repository"))
  })
  await page.route(/\/actions\/backups\.repo\.adopt\/v1\/apply$/, (route) => {
    destinations = m12.destinationsDefault
    return json(route, changeOf("backups.repo.adopt", null, {}))
  })
  await page.route(/\/api\/v1\/changes\/change-backups\.repo\.adopt$/, (route) => json(route, changeOf("backups.repo.adopt", null, {})))

  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}/settings/backup-destinations`)
  const link = page.getByRole("row", { name: /Offsite S3/ }).getByRole("link", { name: "Set up again on web-1" })
  await expect(link).toBeVisible()
  await tabTo(page, link)
  await page.keyboard.press("Enter")
  const again = page.getByRole("button", { name: "Set up again: Offsite S3" })
  await expect(page.getByText("Password not held by Darkpanel")).toBeVisible()
  await expect(page.getByText("No new credentials")).toBeVisible()
  await tabTo(page, again)
  await page.keyboard.press("Enter")
  const form = page.getByRole("dialog", { name: "Set up the repository on web-1 again" })
  await expect(form.getByLabel("Repository password")).toBeFocused()
  await page.keyboard.press("Escape")
  await expect(form).toBeHidden()
  await expect(again, "leaving gives the focus back").toBeFocused()

  await page.keyboard.press("Enter")
  await expect(form.getByLabel("Repository password")).toBeFocused()
  await page.keyboard.type(m12.recoveryKit.password)
  await page.keyboard.press("Enter")
  await expect(page.getByLabel("Authenticator code", { exact: true })).toBeFocused()
  await page.keyboard.type("123456")
  await page.keyboard.press("Enter")
  await expect(form.getByText(m12.locationRefusal)).toBeVisible()
  await expect(form.getByLabel("Location (optional)"), "the refused field has the focus").toBeFocused()
  const older = `${m12.destinationsRestored[0]!.location}/old-name`
  await page.keyboard.type(older)
  await page.keyboard.press("Enter")
  const apply = page.getByRole("dialog", { name: "Set up the repository on web-1 again" }).getByRole("button", { name: "Apply" })
  await expect(apply).toBeEnabled()
  await tabTo(page, apply)
  await page.keyboard.press("Enter")
  await expect(page.locator(".dr-toast-title")).toHaveText("Offsite S3 set up again")
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(again).toHaveCount(0)
  await expect(page.getByText("Password not held by Darkpanel")).toHaveCount(0)
  await expect.poll(() => page.evaluate(() => document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.textContent), "the button is gone, so the header or a heading has the focus").toMatch(/^(Backups|Repository)$/)
  await expect(page.getByRole("button", { name: "Run now: nightly-files" }), "the plans stay").toBeVisible()
  const input = { hostId: HOST_ID, destination: "dst-01", password: m12.recoveryKit.password }
  expect(planned).toEqual([input, { ...input, location: older }])
  expect(other, "nothing was forgotten or set up anew").toEqual([])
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
  await expect(page.getByText("docker-compose.yml")).toBeVisible()
  await page.getByRole("link", { name: "/ (the snapshot's root)" }).click()
  await expect(page.getByRole("link", { name: "srv/" })).toBeVisible()
  await page.goBack()
  await expect(page.getByText("docker-compose.yml")).toBeVisible()
  await page.goBack()
  await expect(page.getByRole("table", { name: "Snapshots" })).toBeVisible()
})

for (const vp of VIEWPORTS) {
  test(`no sideways scroll at ${vp.width}`, async ({ page }) => {
    await open(page, true)
    await page.setViewportSize(vp)
    await page.goto(TAB())
    await expect(page.getByRole("table", { name: "Snapshots" })).toBeVisible()
    expect(await escaping(page)).toEqual([])
  })
}
