import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import { HOST_ID, mockApi } from "./fixtures"
import * as m12 from "../src/modules/m12-fixtures"

// The backup destinations page (spec UI-1, UX-2, UX-10): an SFTP destination
// added by keyboard alone, its public key copied and a test run from a host;
// the page keeps from scrolling sideways at each viewport.
const URL = () => `http://127.0.0.1:${process.env.E2E_PORT}/settings/backup-destinations`
const KNOWN = "[box.example.com]:23 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
const VIEWPORTS = [
  { width: 375, height: 812 },
  { width: 768, height: 1024 },
  { width: 1440, height: 900 },
]

const json = (route: Route, body: unknown) => route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) })

const created = {
  id: "dst-new", name: "Box", kind: "sftp", location: "sftp:u1@box.example.com:/backups", credentialsVersion: 1, hosts: [], outOfDate: [],
  createdAt: "2026-12-13T09:00:00Z",
  sftp: { host: "box.example.com", port: 23, user: "u1", basePath: "/backups", knownHosts: KNOWN, publicKey: m12.sftpPublicKey },
}

async function open(page: Page, list: () => unknown[]) {
  await mockApi(page, { signedIn: true })
  await page.route(/\/api\/v1\/events$/, (route) => route.fulfill({ status: 200, contentType: "text/event-stream", body: "retry: 200\n\n" }))
  await page.route(/\/actions\/backups\.destination\.list\/v1\/read$/, (route) => json(route, { output: { destinations: list() } }))
}

// tabTo presses Tab until target has focus, as a keyboard user reaches it.
async function tabTo(page: Page, target: Locator) {
  for (let i = 0; i < 60; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return
    await page.keyboard.press("Tab")
  }
  await expect(target).toBeFocused()
}

test("add an SFTP destination by keyboard", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"])
  let destinations: unknown[] = []
  const planned: unknown[] = []
  await open(page, () => destinations)
  await page.route(/\/actions\/backups\.destination\.create\/v1\/plan$/, async (route) => {
    planned.push(route.request().postDataJSON())
    await json(route, { planId: "plan-dst", hostId: null, action: "backups.destination.create", version: 1, inputHash: "sha256:fixture", diff: [{ op: "+", text: "destination Box, sftp" }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null })
  })
  await page.route(/\/actions\/backups\.destination\.create\/v1\/apply$/, async (route) => {
    destinations = [created]
    await json(route, { id: "change-dst", hostId: null, action: "backups.destination.create", version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: "2026-12-13T09:00:00Z", updatedAt: "2026-12-13T09:00:00Z", revertDeadline: null, output: created, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null })
  })
  let probed: unknown = null
  await page.route(/\/actions\/backups\.destination\.test\/v1\/read$/, async (route) => {
    probed = route.request().postDataJSON()
    await json(route, { output: { result: "reachable" } })
  })

  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(URL())
  const add = page.getByRole("button", { name: "Add destination" })
  await expect(add).toBeVisible()
  await tabTo(page, add)
  await page.keyboard.press("Enter")
  const form = page.getByRole("dialog", { name: "Add a backup destination" })
  await expect(form.getByLabel("Name")).toBeFocused()
  await page.keyboard.type("Box")
  // The kind is the radio group before the name: SFTP is two steps right of S3.
  await page.keyboard.press("Shift+Tab")
  await page.keyboard.press("ArrowRight")
  await page.keyboard.press("ArrowRight")
  await expect(form.getByLabel("Host", { exact: true })).toBeVisible()
  await page.keyboard.press("Tab")
  await expect(form.getByLabel("Name")).toBeFocused()
  for (const [label, value] of [["Host", "box.example.com"], ["Port", "23"], ["User", "u1"], ["Base path", "/backups"], ["Host key line", KNOWN]] as const) {
    await page.keyboard.press("Tab")
    await expect(form.getByLabel(label, { exact: true })).toBeFocused()
    await page.keyboard.press("ControlOrMeta+a")
    await page.keyboard.type(value)
  }
  await page.keyboard.press("Tab")
  await page.keyboard.press("Tab")
  await expect(form.getByRole("button", { name: "Review change" })).toBeFocused()
  await page.keyboard.press("Enter")
  const change = page.getByRole("dialog", { name: "Add the destination Box" })
  const apply = change.getByRole("button", { name: "Apply" })
  // Apply takes no focus until the plan has answered.
  await expect(apply).toBeEnabled()
  await tabTo(page, apply)
  await page.keyboard.press("Enter")
  await expect(change.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(change).toBeHidden()
  await expect(page.getByRole("cell", { name: "Box", exact: true })).toBeVisible()
  expect(planned[0]).toMatchObject({ input: { name: "Box", kind: "sftp", sftp: { host: "box.example.com", port: 23, user: "u1", basePath: "/backups", knownHosts: KNOWN } } })

  const menu = page.getByRole("button", { name: "Actions for Box" })
  await tabTo(page, menu)
  await page.keyboard.press("Enter")
  await expect(page.getByRole("menuitem", { name: "Edit" })).toBeFocused()
  await page.keyboard.press("Enter")
  const edit = page.getByRole("dialog", { name: "Edit destination Box" })
  const copy = edit.getByRole("button", { name: "Copy public key" })
  await expect(edit.getByLabel("Name")).toBeFocused()
  await tabTo(page, copy)
  await page.keyboard.press("Enter")
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(m12.sftpPublicKey)
  await page.keyboard.press("Escape")
  await expect(edit).toBeHidden()

  await expect(menu).toBeFocused()
  await page.keyboard.press("Enter")
  await expect(page.getByRole("menuitem", { name: "Edit" })).toBeFocused()
  await page.keyboard.press("ArrowDown")
  await expect(page.getByRole("menuitem", { name: "Test" })).toBeFocused()
  await page.keyboard.press("Enter")
  const dialog = page.getByRole("dialog", { name: "Test Box" })
  const run = dialog.getByRole("button", { name: "Test", exact: true })
  await tabTo(page, run)
  await page.keyboard.press("Enter")
  await expect(dialog.getByRole("status")).toContainText("Reachable:")
  expect(probed).toEqual({ input: { destination: "dst-new", hostId: HOST_ID } })
})

for (const vp of VIEWPORTS) {
  test(`no sideways scroll at ${vp.width}`, async ({ page }) => {
    await open(page, () => m12.destinationsDefault)
    await page.setViewportSize(vp)
    await page.goto(URL())
    await expect(page.getByText("Storage box").first()).toBeVisible()
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  })
}
