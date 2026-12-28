import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import { HOST_ID, mockApi } from "./fixtures"
import { escaping } from "./page-checks"
import * as m12 from "../src/modules/m12-fixtures"

// The backup destinations page (spec UI-1, UX-2, UX-10): an SFTP destination
// added by keyboard alone, its public key copied and a test run from a host; one
// edited so that a host its plan named is left out; one deleted with its hosts
// given up; the page and its table keep from scrolling sideways at each viewport.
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

// tabs gives the hosts their M12 tabs.
async function open(page: Page, list: () => unknown[], tabs = false) {
  await mockApi(page, { signedIn: true, m12: tabs })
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
  const key = page.getByRole("dialog", { name: "Add this key for Box" })
  await expect(key.getByLabel("Public key", { exact: true })).toHaveValue(m12.sftpPublicKey)
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)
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

const planOf = (action: string, hostId: string | null, confirmation: string, diff: object[]) => ({ planId: `plan-${action}`, hostId, action, version: 1, inputHash: "sha256:fixture", diff, guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation })
const changeOf = (action: string, hostId: string | null) => ({ id: `change-${action}`, hostId, action, version: 1, class: "irreversible", state: "completed", actor: "user:admin", createdAt: "2026-12-13T09:00:00Z", updatedAt: "2026-12-13T09:00:00Z", revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null })

// The controller notices a forget at its next look at the host, up to a minute
// after the change has ended: too late for the page the operator opens next.
test("a repository forgotten on its host frees the destination without a reload", async ({ page }) => {
  await page.clock.install()
  const s3 = { ...m12.destinationsDefault[0]!, hosts: ["web-1"] }
  let destinations: unknown[] = [s3]
  let repos = m12.reposDefault
  await open(page, () => destinations, true)
  await page.route(/\/actions\/backups\.repo\.list\/v1\/read$/, (route) => json(route, { output: { repos } }))
  await page.route(/\/actions\/backups\.plan\.list\/v1\/read$/, (route) => json(route, { output: { plans: [] } }))
  await page.route(/\/actions\/backups\.repo\.forget\/v1\/plan$/, (route) => json(route, planOf("backups.repo.forget", HOST_ID, "web-1", [{ op: "-", text: "Darkpanel's record and secrets of the repository" }])))
  await page.route(/\/actions\/backups\.repo\.forget\/v1\/apply$/, (route) => {
    repos = []
    return json(route, changeOf("backups.repo.forget", HOST_ID))
  })
  // Every host whose password is still held is named, however many there are.
  const held = Array.from({ length: 40 }, (_, i) => `tenant-${i}-${"x".repeat(50)}`).join(", ")
  const lines = [
    { op: "-", text: `s3 destination Offsite S3: ${s3.location}` },
    { op: " ", text: "repositories already at this location are not touched" },
    { op: "-", text: `the repository passwords the controller still holds for ${held}` },
    { op: " ", text: "afterwards only the recovery kits of these hosts open their backups; a deleted password cannot be brought back" },
  ]
  await page.route(/\/actions\/backups\.destination\.delete\/v1\/plan$/, (route) => json(route, planOf("backups.destination.delete", null, s3.name, lines)))
  await page.route(/\/actions\/backups\.destination\.delete\/v1\/apply$/, (route) => {
    destinations = []
    return json(route, changeOf("backups.destination.delete", null))
  })
  await page.route(/\/api\/v1\/changes\/change-backups\.destination\.delete$/, (route) => json(route, changeOf("backups.destination.delete", null)))

  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}/hosts/${HOST_ID}/backups`)
  await page.getByRole("button", { name: "Actions for Offsite S3" }).click()
  await page.getByRole("menuitem", { name: "Forget" }).click()
  const forget = page.getByRole("dialog", { name: "Forget Offsite S3" })
  await forget.getByLabel("Type web-1 to confirm").fill("web-1")
  await forget.getByRole("button", { name: "Forget" }).click()
  await expect(forget.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByText("No repository on this host")).toBeVisible()

  await page.getByRole("link", { name: "Backup destinations" }).click()
  await expect(page.getByRole("cell", { name: "web-1", exact: true })).toBeVisible()
  await page.getByRole("button", { name: "Actions for Offsite S3" }).click()
  const remove = page.getByRole("menuitem", { name: /^Delete/ })
  await expect(remove).toContainText("Used by web-1")
  await expect(remove).toHaveAttribute("data-disabled")

  destinations = [{ ...s3, hosts: [] }]
  await page.clock.fastForward(60_000)
  await expect(page.getByRole("cell", { name: "None", exact: true, includeHidden: true })).toBeVisible()
  await expect(remove).toHaveText("Delete")
  await remove.click()
  await expect(page.locator("[role=menu]"), "the closing menu is off the page").toHaveCount(0)

  const dialog = page.getByRole("dialog", { name: "Delete Offsite S3" })
  const plan = dialog.getByLabel("Planned changes")
  for (const { text } of lines) await expect(plan).toContainText(text)
  await page.setViewportSize(VIEWPORTS[0]!)
  expect(await escaping(page)).toEqual([])
  expect(await plan.evaluate((el) => el.scrollWidth - el.clientWidth), "the plan's lines wrap").toBe(0)
  await dialog.getByLabel("Type Offsite S3 to confirm").fill(s3.name)
  await dialog.getByRole("button", { name: "Delete" }).click()
  await expect(dialog.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByText("No backup destinations yet")).toBeVisible()
})

test("a destination whose hosts never free it is deleted by keyboard, giving them up", async ({ page }) => {
  let destinations = m12.destinationsRestored
  const planned: unknown[] = []
  await open(page, () => destinations)
  const plan = [
    { op: "-", text: "the repository passwords the controller still holds for old-1" },
    { op: " ", text: "given up without word from them that they forgot their repository, so they may need the password again: old-1, web-1" },
  ]
  await page.route(/\/actions\/backups\.destination\.delete\/v1\/plan$/, (route) => {
    planned.push((route.request().postDataJSON() as { input: unknown }).input)
    return json(route, planOf("backups.destination.delete", null, "Backblaze archive", plan))
  })
  await page.route(/\/actions\/backups\.destination\.delete\/v1\/apply$/, (route) => {
    destinations = destinations.filter((d) => d.name !== "Backblaze archive")
    return json(route, changeOf("backups.destination.delete", null))
  })
  await page.route(/\/api\/v1\/changes\/change-backups\.destination\.delete$/, (route) => json(route, changeOf("backups.destination.delete", null)))

  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(URL())
  await page.getByRole("button", { name: "Actions for Offsite S3" }).click()
  await expect(page.getByRole("menuitem", { name: /^Delete/ }), "only the hosts that have to forget hold it up").toHaveText("DeleteUsed by app-1, db-1, mail-1")
  await page.keyboard.press("Escape")
  const menu = page.getByRole("button", { name: "Actions for Backblaze archive" })
  await tabTo(page, menu)
  await page.keyboard.press("Enter")
  await expect(page.getByRole("menuitem", { name: "Edit" })).toBeFocused()
  await page.keyboard.press("End")
  await expect(page.getByRole("menuitem", { name: "Delete", exact: true })).toBeFocused()
  await page.keyboard.press("Enter")
  const dialog = page.getByRole("dialog", { name: "Delete Backblaze archive" })
  await expect(dialog.getByText("Darkpanel holds no password for web-1. Afterwards only its recovery kit opens its backups.")).toBeVisible()
  for (const { text } of plan) await expect(dialog.getByLabel("Planned changes")).toContainText(text)
  const phrase = dialog.getByLabel("Type Backblaze archive to confirm")
  await tabTo(page, phrase)
  await page.keyboard.type("Backblaze archive")
  await tabTo(page, dialog.getByRole("button", { name: "Delete" }))
  await page.keyboard.press("Enter")
  await expect(dialog.getByTestId("change-done")).toBeVisible()
  await expect(page.getByRole("cell", { name: "Backblaze archive", includeHidden: true })).toHaveCount(0)
  await page.keyboard.press("Escape")
  await expect(dialog).toBeHidden()
  await expect(page.getByRole("button", { name: "Add destination" }), "the row is gone, so the page's button has the focus").toBeFocused()
  expect(planned).toEqual([{ id: "dst-02", giveUp: ["old-1", "web-1"] }])
})

test("an edit the controller refuses without a new key pair leads to its box, by keyboard", async ({ page }) => {
  let destinations = m12.destinationsRestored
  const planned: unknown[] = []
  const changed = () => ({ ...changeOf("backups.destination.update", null), output: m12.destinationsDefault.find((d) => d.name === "Storage box") })
  await open(page, () => destinations)
  await page.route(/\/actions\/backups\.destination\.update\/v1\/plan$/, (route) => {
    const { newKeyPair } = (route.request().postDataJSON() as { input: { newKeyPair?: boolean } }).input
    planned.push(newKeyPair)
    if (newKeyPair === true) return json(route, { ...planOf("backups.destination.update", null, "", [{ op: "+", text: "a new ed25519 key pair; add its public key to the server's authorized_keys" }]), confirmation: null })
    return route.fulfill({ status: 422, contentType: "application/problem+json", body: JSON.stringify({ type: "about:blank", title: "Invalid input", status: 422, code: "request.invalid_input", detail: "the destination settings are invalid", errors: [{ path: "/newKeyPair", message: m12.newKeyPairRefusal }] }) })
  })
  await page.route(/\/actions\/backups\.destination\.update\/v1\/apply$/, (route) => {
    destinations = m12.destinationsDefault
    return json(route, changed())
  })
  await page.route(/\/api\/v1\/changes\/change-backups\.destination\.update$/, (route) => json(route, changed()))

  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(URL())
  const way = page.getByRole("button", { name: "Make a new key pair of Storage box" })
  await expect(way).toBeVisible()
  await tabTo(page, way)
  await page.keyboard.press("Enter")
  const form = page.getByRole("dialog", { name: "Edit destination Storage box" })
  await expect(form.getByLabel("Name")).toBeFocused()
  await page.keyboard.press("Enter")
  const box = form.getByRole("checkbox", { name: "Make a new key pair" })
  await expect(form.getByText(m12.newKeyPairRefusal)).toBeVisible()
  await expect(box, "the refused field has the focus").toBeFocused()
  await page.keyboard.press("Space")
  await tabTo(page, form.getByRole("button", { name: "Review change" }))
  await page.keyboard.press("Enter")
  const change = page.getByRole("dialog", { name: "Edit Storage box" })
  await expect(change.getByRole("button", { name: "Apply" })).toBeEnabled()
  await tabTo(page, change.getByRole("button", { name: "Apply" }))
  await page.keyboard.press("Enter")
  await expect(page.getByRole("dialog", { name: "Add this key for Storage box" })).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(way, "its work is done").toHaveCount(0)
  await expect.poll(() => page.evaluate(() => document.activeElement?.textContent), "the focus is not dropped with the button").toMatch(/^(Add destination|Backup destinations)$/)
  expect(planned).toEqual([undefined, true])
})

// Only the plan tells an admin which hosts a restored controller begins to send
// the credentials, so the way back to the form and the choice there have to work.
test("a host that the plan names is left out of the edit by keyboard", async ({ page }) => {
  let destinations = m12.destinationsRestored
  const planned: unknown[] = []
  await open(page, () => destinations)
  await page.route(/\/actions\/backups\.destination\.update\/v1\/plan$/, (route) => {
    const { withhold } = (route.request().postDataJSON() as { input: { withhold?: string[] } }).input
    planned.push(withhold)
    return json(route, { ...planOf("backups.destination.update", null, "", withhold === undefined ? m12.planRestored : m12.planWithheld), confirmation: null })
  })
  await page.route(/\/actions\/backups\.destination\.update\/v1\/apply$/, (route) => {
    destinations = destinations.map((d, i) => (i === 0 ? { ...d, newerCredentials: ["web-1"], credentialsWithheld: ["app-2", "db-1", "web-1"] } : d))
    return json(route, changeOf("backups.destination.update", null))
  })
  await page.route(/\/api\/v1\/changes\/change-backups\.destination\.update$/, (route) => json(route, changeOf("backups.destination.update", null)))

  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(URL())
  await expect(page.getByText("No new credentials for web-1").first()).toBeVisible()
  await tabTo(page, page.getByRole("button", { name: "Actions for Offsite S3" }))
  await page.keyboard.press("Enter")
  await expect(page.getByRole("menuitem", { name: "Edit" })).toBeFocused()
  await page.keyboard.press("Enter")
  const form = page.getByRole("dialog", { name: "Edit destination Offsite S3" })
  await expect(form.getByLabel("Name")).toBeFocused()
  await tabTo(page, form.getByLabel("Secret access key"))
  await page.keyboard.type("the-current-key")
  await page.keyboard.press("Enter")
  const change = page.getByRole("dialog", { name: "Edit Offsite S3" })
  const plan = change.getByLabel("Planned changes")
  await expect(plan).toContainText("sent to app-1, db-1, mail-1 from now on")
  await expect(plan).toContainText("name the host in withhold")
  await page.keyboard.press("Escape")

  const review = form.getByRole("button", { name: "Review change" })
  await expect(review, "the plan's close leads back to the form").toBeFocused()
  await tabTo(page, form.getByRole("button", { name: "Withhold the credentials from a host" }))
  await page.keyboard.press("Enter")
  const choice = form.getByRole("group", { name: "Withhold the credentials from" })
  await expect(choice.getByRole("checkbox", { name: "app-1" }), "the first host takes the focus").toBeFocused()
  await expect(choice.getByRole("checkbox")).toHaveCount(4)
  await expect(choice.getByText("A ticked host is sent none, even after an undo, until an admin sets it up here again.")).toBeVisible()
  await page.keyboard.press("Tab")
  await page.keyboard.press("Space")
  await expect(choice.getByRole("checkbox", { name: "db-1" })).toBeChecked()
  await tabTo(page, review)
  await page.keyboard.press("Enter")
  await expect(plan).toContainText("sent to db-1 no more")
  await expect(change.getByRole("button", { name: "Apply" })).toBeEnabled()
  await tabTo(page, change.getByRole("button", { name: "Apply" }))
  await page.keyboard.press("Enter")
  await expect(change.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(page.getByRole("link", { name: "Set up again on db-1" }), "the page tells how the host gets them back").toBeVisible()
  expect(planned).toEqual([undefined, ["db-1"]])
})

for (const vp of VIEWPORTS) {
  test(`no sideways scroll at ${vp.width}`, async ({ page }) => {
    await open(page, () => m12.destinationsRestored)
    await page.setViewportSize(vp)
    await page.goto(URL())
    await expect(page.getByText("Storage box").first()).toBeVisible()
    expect(await escaping(page)).toEqual([])
    const table = page.getByRole("region", { name: "Backup destinations table" })
    expect(await table.evaluate((el) => el.scrollWidth - el.clientWidth), "nothing a host needs is out of sight").toBeLessThanOrEqual(1)
  })
}
