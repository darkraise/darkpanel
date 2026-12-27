import { expect, test, type Page } from "@playwright/test"
import { HOST_ID, mockApi } from "./fixtures"
import * as m12 from "../src/modules/m12-fixtures"

// A button that works keeps the keyboard focus, also when it is pressed again.
// The unit tests cannot see it lost: jsdom leaves the focus on a disabled one.
const url = (path: string) => `http://127.0.0.1:${process.env.E2E_PORT}${path}`

// held answers a read or an apply only when its release is called.
async function held(page: Page, path: RegExp, answer: (n: number) => { status?: number; body: unknown }) {
  const waiting: (() => void)[] = []
  let asked = 0
  await page.route(path, async (route) => {
    const n = asked++
    await new Promise<void>((resolve) => waiting.push(resolve))
    const { status = 200, body } = answer(n)
    await route.fulfill({ status, contentType: status === 200 ? "application/json" : "application/problem+json", body: JSON.stringify(body) })
  })
  return { asked: () => asked, release: () => waiting.shift()?.() }
}

const refusal = (status: number, code: string, detail: string) => ({ status, body: { type: "about:blank", title: detail, status, detail, code } })

// works presses name and expects it to hold the focus until its work ends.
async function works(page: Page, name: string, work: { asked: () => number; release: () => void }) {
  const button = page.getByRole("button", { name, exact: true })
  await expect(button).toBeEnabled()
  await button.focus()
  const before = work.asked()
  await page.keyboard.press("Enter")
  await expect(button).toHaveAttribute("aria-busy", "true")
  await expect(button).toBeFocused()
  await page.keyboard.press("Enter")
  await page.keyboard.press("Space")
  expect(work.asked(), "asked once").toBe(before + 1)
  work.release()
  return button
}

test("Send test", async ({ page }) => {
  await mockApi(page, { signedIn: true })
  const channel = { id: "c1", kind: "ntfy", name: "Phone", minSeverity: "info", kinds: [], groupIds: [], enabled: true, createdAt: "2026-11-20T08:00:00Z", lastDelivery: null, ntfy: { server: "https://ntfy.sh", topic: "x", tokenSet: false } }
  await page.route(/notify\.channel\.list\/v1\/read$/, (route) => route.fulfill({ json: { output: { channels: [channel] } } }))
  const sent = await held(page, /notify\.channel\.test\/v1\/read$/, () => ({ body: { output: { delivered: true, code: "" } } }))
  await page.goto(url("/settings/notifications"))
  const button = await works(page, "Send test", sent)
  await expect(page.getByText("Delivered", { exact: true })).toBeVisible()
  await expect(button).toBeFocused()
})

test("Load older entries, up to the end of the log", async ({ page }) => {
  await mockApi(page, { signedIn: true })
  const page1 = { entries: [{ id: "a0", at: "2026-10-19T08:00:00Z", actor: "user:u1", hostId: null, action: "core.token.create", version: 1, phase: "apply", changeId: null, input: {}, result: "ok", errorCode: null, source: "127.0.0.1" }], nextBefore: "a0" }
  const older = await held(page, /core\.audit\.list\/v1\/read$/, (n) => ({ body: { output: { entries: page1.entries.map((e) => ({ ...e, id: `a${n}` })), nextBefore: n < 2 ? `a${n}` : null } } }))
  await page.goto(url("/audit"))
  // The page is loaded on demand, for which a cold development server takes its time.
  await page.getByRole("heading", { level: 1, name: "Audit log" }).waitFor()
  await expect.poll(older.asked).toBe(1)
  older.release()
  const button = await works(page, "Load older entries", older)
  await expect(page.getByRole("listitem")).toHaveCount(2)
  await expect(button).toBeFocused()
  await works(page, "Load older entries", older)
  await expect(page.getByText("No older entries.")).toBeFocused()
})

test("Show more", async ({ page }) => {
  await mockApi(page, { signedIn: true, m12: true })
  const pages = [0, 1, 2].map((i) => m12.snapshotsWorst.slice(i * 20, (i + 1) * 20))
  const more = await held(page, /backups\.snapshot\.list\/v1\/read$/, (n) => ({ body: { output: { snapshots: pages[n], cursor: `page-${n}` } } }))
  await page.goto(url(`/hosts/${HOST_ID}/backups`))
  await expect.poll(more.asked).toBe(1)
  more.release()
  const button = await works(page, "Show more", more)
  await expect(page.getByText("Showing 40 snapshots")).toBeVisible()
  await expect(button).toBeFocused()
})

test("Show more of the last page, whose text takes the focus while the rows stay in place", async ({ page }) => {
  await mockApi(page, { signedIn: true, m12: true })
  const pages = [m12.snapshotsWorst.slice(0, 20), m12.snapshotsWorst.slice(20, 60)]
  const more = await held(page, /backups\.snapshot\.list\/v1\/read$/, (n) => (n === 1 ? refusal(409, "backups.busy", "the repository is locked") : { body: { output: { snapshots: pages[Math.min(n, 1)], ...(n === 0 && { cursor: "page-1" }) } } }))
  await page.goto(url(`/hosts/${HOST_ID}/backups`))
  await expect.poll(more.asked).toBe(1)
  more.release()
  await works(page, "Show more", more)
  await expect(page.getByText("Couldn't load more snapshots: the repository is locked")).toBeVisible()
  await expect(page.getByRole("button", { name: "Retry" })).toBeFocused()
  const last = page.getByRole("table", { name: "Snapshots" }).getByRole("row").nth(20)
  const before = (await last.boundingBox())!.y
  await works(page, "Retry", more)
  const text = page.getByText("Showing all 60 snapshots")
  await expect(text).toBeFocused()
  await expect(text).not.toBeInViewport()
  expect(Math.abs((await last.boundingBox())!.y - before), "the row above the new ones").toBeLessThan(120)
})

test("Retry, until the list is there and its heading takes the focus", async ({ page }) => {
  await mockApi(page, { signedIn: true, m12: true })
  const read = await held(page, /databases\.instance\.list\/v1\/read$/, (n) => (n < 2 ? refusal(409, "host.offline", "the host is offline") : { body: { output: m12.instancesDefault } }))
  await page.goto(url(`/hosts/${HOST_ID}/databases`))
  await expect.poll(read.asked).toBe(1)
  read.release()
  const button = await works(page, "Retry", read)
  await expect(button).toHaveAttribute("aria-busy", "false")
  await expect(button).toBeFocused()
  await works(page, "Retry", read)
  await expect(page.getByRole("table", { name: "Database instances" })).toBeVisible()
  await expect(page.getByRole("heading", { level: 2, name: "Databases" })).toBeFocused()
})

test("Upload, which asks for the code first", async ({ page }) => {
  await mockApi(page, { signedIn: true, m11: true, console: true })
  const sent = await held(page, /\/files\/upload\?/, () => ({ body: { sha256: "", size: 1 } }))
  await page.goto(url(`/hosts/${HOST_ID}/console?path=/etc`))
  const button = page.getByRole("button", { name: "Upload", exact: true })
  await button.focus()
  const chooser = page.waitForEvent("filechooser")
  await page.keyboard.press("Enter")
  await (await chooser).setFiles({ name: "motd", mimeType: "text/plain", buffer: Buffer.from("x") })
  await expect(page.getByLabel("Authenticator code", { exact: true })).toBeFocused()
  await page.keyboard.type("123456")
  await page.keyboard.press("Enter")
  await expect.poll(sent.asked).toBe(1)
  await expect(button).toBeFocused()
  sent.release()
  await expect(page.locator(".dr-toast-title", { hasText: "Uploaded motd" })).toBeVisible()
  await expect(button).toBeFocused()
})

test("Reveal, when the code is not given", async ({ page }) => {
  await mockApi(page, { signedIn: true, m12: true })
  await page.route(/databases\.superuser\.reveal\/v1\/reveal$/, (route) => route.fulfill({ status: 403, contentType: "application/problem+json", body: JSON.stringify(refusal(403, "auth.step_up_required", "enter an authenticator code to continue").body) }))
  await page.goto(url(`/hosts/${HOST_ID}/databases`))
  await page.getByRole("button", { name: "shop-db", exact: true }).click()
  const reveal = page.getByRole("button", { name: "Reveal superuser password" })
  await reveal.focus()
  await page.keyboard.press("Enter")
  await expect(page.getByLabel("Authenticator code", { exact: true })).toBeFocused()
  await page.keyboard.press("Escape")
  await expect(page.getByLabel("Authenticator code", { exact: true })).toHaveCount(0)
  await expect(reveal).toBeFocused()
})

// runNow opens the change dialog of a plan's run, whose first apply is refused.
async function runNow(page: Page) {
  await mockApi(page, { signedIn: true, m12: true })
  const plan = { planId: "p1", hostId: HOST_ID, action: "backups.plan.run", version: 1, inputHash: "h", diff: [{ op: "~", text: "start nightly-files" }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null }
  const change = { id: "change-run", hostId: HOST_ID, action: "backups.plan.run", version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: "2026-12-13T09:00:00Z", updatedAt: "2026-12-13T09:00:00Z", revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null }
  await page.route(/backups\.plan\.run\/v1\/plan$/, (route) => route.fulfill({ json: plan }))
  await page.route(/changes\/change-run$/, (route) => route.fulfill({ json: change }))
  const applied = await held(page, /backups\.plan\.run\/v1\/apply$/, (n) => (n === 0 ? refusal(409, "core.change_busy", "another change holds the plan") : { body: change }))
  await page.goto(url(`/hosts/${HOST_ID}/backups`))
  await page.getByRole("button", { name: "Run now: nightly-files" }).click()
  return applied
}

test("Apply, when it is refused and when it goes through", async ({ page }) => {
  const applied = await runNow(page)
  const button = await works(page, "Apply", applied)
  await expect(page.getByText("another change holds the plan")).toBeVisible()
  await expect(button).toBeFocused()
  await works(page, "Apply", applied)
  await expect(page.getByTestId("change-done")).toBeVisible()
  await expect(page.locator(".dr-overlay-footer").getByRole("button", { name: "Close" })).toBeFocused()
})

test("Enter held down applies once, and neither tries again nor closes the result", async ({ page }) => {
  const applied = await runNow(page)
  const button = page.getByRole("button", { name: "Apply", exact: true })
  await expect(button).toBeEnabled()
  await button.focus()
  // A second down without an up between them is the key's repeat.
  const hold = async (answer: () => Promise<void>) => {
    await page.keyboard.down("Enter")
    await expect(button).toHaveAttribute("aria-busy", "true")
    applied.release()
    await answer()
    await page.keyboard.down("Enter")
    await page.keyboard.up("Enter")
  }
  await hold(() => expect(page.getByText("another change holds the plan")).toBeVisible())
  await expect(button).toHaveAttribute("aria-busy", "false")
  expect(applied.asked()).toBe(1)
  await hold(() => expect(page.getByTestId("change-done")).toBeVisible())
  await expect(page.getByTestId("change-done")).toBeVisible()
  await expect(page.locator(".dr-overlay-footer").getByRole("button", { name: "Close" })).toBeFocused()
})

test("Apply of a change that waits for Confirm, which a second Enter leaves open", async ({ page }) => {
  await mockApi(page, { signedIn: true, m11: true })
  await page.goto(url(`/hosts/${HOST_ID}/tuning`))
  await page.getByLabel("net.core.somaxconn at boot").fill("8192")
  await page.getByRole("button", { name: "Review changes" }).click()
  const button = page.getByRole("button", { name: "Apply", exact: true })
  await expect(button).toBeEnabled()
  await button.focus()
  await page.keyboard.press("Enter")
  await expect(page.getByRole("timer")).toBeVisible()
  await page.keyboard.press("Enter")
  await expect(page.getByRole("group", { name: "Applied change" })).toBeFocused()
  await page.keyboard.press("Tab")
  await expect(page.getByRole("button", { name: "Confirm", exact: true })).toBeFocused()
  await page.keyboard.press("Enter")
  await expect(page.getByTestId("change-done")).toBeVisible()
  await expect(page.locator(".dr-overlay-footer").getByRole("button", { name: "Close" })).toBeFocused()
})

test("Sign in, once for each answer", async ({ page }) => {
  await mockApi(page, { signedIn: false })
  const login = await held(page, /auth\/login$/, () => refusal(401, "auth.invalid", "The sign-in failed."))
  await page.goto(url("/login"))
  await page.getByLabel("Username").fill("mia")
  await page.getByLabel("Password").fill("correct horse")
  await page.getByLabel("Authentication code").fill("123456")
  await page.keyboard.press("Enter")
  await expect(page.getByRole("button", { name: "Sign in" })).toHaveAttribute("aria-busy", "true")
  await page.keyboard.press("Enter")
  expect(login.asked(), "Enter in a field sends nothing while the first answer is out").toBe(1)
  login.release()
  await expect(page.getByRole("alert")).toBeVisible()
  const button = await works(page, "Sign in", login)
  await expect(button).toHaveAttribute("aria-busy", "false")
  await expect(button).toBeFocused()
})
