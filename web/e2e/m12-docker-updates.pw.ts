import { expect, test, type Page } from "@playwright/test"
import * as m12 from "../src/modules/m12-fixtures"
import { dockerOf, HOST_ID, mockApi } from "./fixtures"
import { escaping } from "./page-checks"

// The image updates of the Docker tab by the keyboard alone (UX-8): a check,
// a project's update through its stack, and an update window, with the focus
// given back after each.
const url = (path: string) => `http://127.0.0.1:${process.env.E2E_PORT}${path}`
const json = (body: unknown, status = 200) => ({ status, contentType: "application/json", body: JSON.stringify(body) })

type Sent = { action: string; input: Record<string, unknown> }

async function boot(page: Page, scope: true | "operate"): Promise<Sent[]> {
  const sent: Sent[] = []
  let updates: m12.M12ImageUpdates = { ...m12.imagesNeverChecked, containers: m12.imagesEvery.containers.map((c) => ({ ...c, status: "" })), projects: m12.imagesEvery.projects.map((p) => ({ ...p, updateAvailable: false })) }
  const changes = new Map<string, string>()
  await mockApi(page, { signedIn: true, m12: scope })
  await page.route(/\/api\/v1\/events$/, (r) => r.fulfill({ status: 200, contentType: "text/event-stream", body: "retry: 200\n\n" }))
  for (const [name, list] of Object.entries(dockerOf(m12.imagesEvery))) await page.route(new RegExp(`/resources/docker/${name}$`), (r) => r.fulfill(json({ [name]: list })))
  await page.route(/\/actions\/docker\.images\.updates\/v1\/read$/, (r) => r.fulfill(json({ output: updates })))
  await page.route(/\/actions\/docker\.images\.check\/v1\/read$/, async (r) => {
    sent.push({ action: "docker.images.check", input: (r.request().postDataJSON() as { input: Record<string, unknown> }).input })
    await new Promise((done) => setTimeout(done, 400))
    updates = m12.imagesEvery
    await r.fulfill(json({ output: updates }))
  })
  await page.route(/\/actions\/[^/]+\/v1\/(plan|apply)$/, (r) => {
    const [, action, step] = /actions\/([^/]+)\/v1\/(plan|apply)$/.exec(r.request().url())!
    if (step === "plan") {
      sent.push({ action: action!, input: (r.request().postDataJSON() as { input: Record<string, unknown> }).input })
      return r.fulfill(json({ planId: `plan-${action}`, hostId: HOST_ID, action, version: 1, inputHash: "sha256:fixture", diff: [{ op: "+", text: action }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null }))
    }
    changes.set(`change-${action}`, action!)
    if (action === "stacks.stack.update") {
      updates = { ...updates, projects: updates.projects.map((p) => (p.project === "shop" ? { ...p, updateAvailable: false } : p)), containers: updates.containers.map((c) => (c.name === "shop-web-1" ? { ...c, status: "current", update: false } : c)) }
    }
    return r.fulfill(json(change(`change-${action}`, action!), 202))
  })
  await page.route(/\/api\/v1\/changes\/change-[^/]+$/, (r) => {
    const id = r.request().url().split("/").pop()!
    return r.fulfill(json(change(id, changes.get(id) ?? "")))
  })
  await page.goto(url(`/hosts/${HOST_ID}/docker`))
  await expect(page.getByRole("table", { name: "Docker containers" })).toBeVisible()
  return sent
}

const change = (id: string, action: string) => ({ id, hostId: HOST_ID, action, version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: m12.m12Now, updatedAt: m12.m12Now, revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null })

async function projects(page: Page) {
  await page.getByRole("tab", { name: "Projects" }).focus()
  await page.keyboard.press("Enter")
  await expect(page.getByRole("list", { name: "Compose projects" })).toBeVisible()
}

async function apply(page: Page) {
  const button = page.getByRole("button", { name: "Apply" })
  await expect(button).toBeEnabled()
  await button.focus()
  await page.keyboard.press("Enter")
  await expect(page.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
}

const updated = (page: Page) => page.getByRole("status", { name: "Image updates of shop" })

test("an operator checks the images and updates a stack's project", async ({ page }) => {
  const sent = await boot(page, "operate")
  await expect(page.getByText("Not checked yet")).toBeVisible()
  const check = page.getByRole("button", { name: "Check now" })
  await check.focus()
  await page.keyboard.press("Enter")
  await expect(page.getByText("Checking, up to 5 min")).toBeVisible()
  await expect(check).toBeFocused()
  await expect(page.getByRole("table", { name: "Docker containers" }).getByText("Not found, or private")).toBeVisible()
  await expect(page.locator(".dr-toast-title", { hasText: "Images checked" })).toBeVisible()
  await expect(check).toBeFocused()

  await page.getByRole("tab", { name: "All" }).focus()
  await page.keyboard.press("ArrowRight")
  await expect(page.getByRole("table", { name: "Docker containers" }).getByRole("link", { name: /^(?!Update available)/ })).toHaveText(["darkpanel-db-shop-db", "shop-web-1"])
  await expect(page.getByRole("tab", { name: "Update available" })).toBeFocused()

  await projects(page)
  const update = page.getByRole("button", { name: "Update shop", exact: true })
  await update.focus()
  await page.keyboard.press("Enter")
  await expect(page.getByRole("dialog", { name: "Update project shop" }).getByText(/^web: nginx:1\.27, new image [0-9a-f]{12}$/)).toBeVisible()
  await apply(page)
  await expect(page.locator(".dr-toast-title", { hasText: "shop updated" })).toBeVisible()
  await expect(updated(page)).toHaveText("No updates")
  // Its button is gone with the update.
  await expect(update).toHaveCount(0)
  await expect(page.getByRole("button", { name: "Check now" })).toBeFocused()
  expect(sent).toEqual([
    { action: "docker.images.check", input: { force: true } },
    { action: "stacks.stack.update", input: { name: "shop" } },
  ])
})

test("an admin sets a project's update window, and one under an hour is refused", async ({ page }) => {
  const sent = await boot(page, true)
  await projects(page)
  const open = page.getByRole("button", { name: "Change automatic updates of api" })
  await open.focus()
  await page.keyboard.press("Enter")
  const from = page.getByLabel("From", { exact: true })
  await from.focus()
  await page.keyboard.type("23:30")
  await page.keyboard.press("Tab")
  await page.keyboard.type("00:15")
  await page.keyboard.press("Enter")
  await expect(page.getByText("The window is at least 1 hour long")).toBeVisible()
  const to = page.getByLabel("To", { exact: true })
  await expect(to).toBeFocused()
  await page.keyboard.press("ControlOrMeta+a")
  await page.keyboard.type("01:30")
  await page.keyboard.press("Enter")
  await apply(page)
  await expect(page.locator(".dr-toast-title", { hasText: "Automatic updates for api saved" })).toBeVisible()
  await expect(open).toBeFocused()
  expect(sent).toEqual([{ action: "docker.project.autoupdate", input: { project: "api", start: "23:30", end: "01:30" } }])
})

test("the containers stack as cards on a phone, without sideways scroll", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 812 })
  await boot(page, "operate")
  expect(await escaping(page)).toEqual([])
  const stop = page.getByRole("button", { name: "Stop shop-web-1" })
  await stop.scrollIntoViewIfNeeded()
  await expect(stop).toBeInViewport({ ratio: 1 })
  await expect(stop.getByText("Stop")).toBeVisible()
})

for (const width of [1200, 1280, 1440]) {
  test(`the list of containers is in sight whole at ${width}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await mockApi(page, { signedIn: true, m12: true })
    const { containers } = dockerOf(m12.imagesEvery)
    const port = (publicPort: number, privatePort: number) => ({ ip: "0.0.0.0", publicPort, privatePort, proto: "tcp" as const })
    const wide = containers.map((c, i) => ({ ...c, name: `${c.name}-with-a-long-name-${i}`, project: "a-project-of-some-length", service: `service-${i}`, state: "running", health: "unhealthy", ports: [port(18080, 8080), port(18443, 8443)], usage: { cpuPercent: 12.3, memUsage: 676.5 * 2 ** 20, memLimit: 3.8 * 2 ** 30 } }))
    await page.route(/\/resources\/docker\/containers$/, (r) => r.fulfill(json({ containers: wide })))
    await page.route(/\/actions\/docker\.images\.updates\/v1\/read$/, (r) => r.fulfill(json({ output: { ...m12.imagesEvery, containers: m12.imagesEvery.containers.map((c, i) => ({ ...c, name: wide.find((w) => w.name.startsWith(`${c.name}-with`))?.name ?? `x${i}` })) } })))
    await page.goto(url(`/hosts/${HOST_ID}/docker`))
    const table = page.getByRole("table", { name: "Docker containers" })
    await expect(table.getByRole("button", { name: /^Remove / }).first()).toBeVisible()
    expect(await table.evaluate((t) => t.parentElement!.scrollWidth - t.parentElement!.clientWidth), "nothing of a row is out of sight").toBeLessThanOrEqual(1)
  })
}
