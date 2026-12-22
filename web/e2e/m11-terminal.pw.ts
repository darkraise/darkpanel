import { expect, test } from "@playwright/test"
import { HOST_ID, mockApi, mockTerminal } from "./fixtures"
import { filesDefault } from "../src/modules/m11-fixtures"

const url = (path: string) => `http://127.0.0.1:${process.env.E2E_PORT}${path}`

// UX-8: a code opens the terminal through the bridge; typed text reaches the
// shell and its output comes back; a narrower panel sends a resize.
test("echo through the bridge", async ({ page }) => {
  const fixtures = await mockApi(page, { signedIn: true, m11: true, console: true })
  const terminal = await mockTerminal(page)
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(url(`/hosts/${HOST_ID}/console`))
  const code = page.getByRole("dialog", { name: "Enter your authenticator code" }).getByLabel("Authenticator code")
  await expect(code).toBeFocused()
  await page.keyboard.type("123456")
  await page.keyboard.press("Enter")
  await expect(page.getByRole("toolbar", { name: "Terminal" }).getByText("Connected")).toBeVisible()
  expect(terminal.urls).toHaveLength(1)
  const opened = new URL(terminal.urls[0] ?? "")
  expect(opened.searchParams.get("ticket")).toBe("ticket-fixture")
  expect(terminal.urls[0]).not.toContain("123456")

  await page.keyboard.type("echo hi")
  await page.keyboard.press("Enter")
  const rows = page.locator(".xterm-rows > div")
  await expect(rows.filter({ hasText: /^\$ echo hi\s*$/ })).toHaveCount(1)
  await expect(rows.filter({ hasText: /^hi\s*$/ })).toHaveCount(1)

  const before = terminal.resizes.length
  await page.setViewportSize({ width: 900, height: 700 })
  await expect.poll(() => terminal.resizes.length).toBeGreaterThan(before)
  const last = terminal.resizes[terminal.resizes.length - 1]
  expect(last?.cols).toBeGreaterThan(0)
  expect(last?.rows).toBeGreaterThan(0)

  await page.keyboard.press("Control+Shift+L")
  await expect(page.getByRole("toolbar", { name: "Terminal" })).toBeFocused()
  expect(fixtures.unhandled).toEqual([])
})

const console = { id: "console", version: 1, enabled: true, available: true, reason: null, checkedAt: null }

test("the console of another host ends this host's shell", async ({ page }) => {
  await mockApi(page, { signedIn: true, editHost: (h) => ({ ...h, online: true, modules: [console] }) })
  const shells: { first: boolean; typed: string; closed: boolean }[] = []
  await page.routeWebSocket(/\/channels\/console\/terminal\?/, (ws) => {
    const shell = { first: ws.url().includes(HOST_ID), typed: "", closed: false }
    shells.push(shell)
    ws.onMessage((m) => {
      if (typeof m !== "string") shell.typed += m.toString("utf8")
    })
    ws.onClose(() => {
      shell.closed = true
    })
  })
  const connect = async (name: string) => {
    // The terminal's code loads by itself; a shell that opened before would not get the focus.
    await expect(page.getByTestId("terminal-area").locator("textarea")).toBeAttached()
    await expect(page.getByRole("dialog").getByLabel("Authenticator code")).toBeFocused()
    await page.keyboard.type("123456")
    await page.keyboard.press("Enter")
    await expect(page.getByRole("region", { name: `Terminal on ${name}` }).getByText("Connected")).toBeVisible()
  }
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(url(`/hosts/${HOST_ID}/console`))
  await connect("web-1")
  await page.keyboard.type("uptime")
  await page.getByRole("button", { name: "db-1" }).click()
  await page.getByRole("region", { name: "db-1" }).getByRole("link", { name: "Console" }).click()
  await connect("db-1")
  await page.keyboard.type("reboot")
  await expect.poll(() => shells).toEqual([
    { first: true, typed: "uptime", closed: true },
    { first: false, typed: "reboot", closed: false },
  ])
})

test("the browser's Back takes a question for a code away, and the next code is for the host that shows", async ({ page }) => {
  await mockApi(page, { signedIn: true, editHost: (h) => ({ ...h, online: true, modules: [console] }) })
  const posts: string[] = []
  page.on("request", (r) => {
    const { pathname } = new URL(r.url())
    if (/(files\/delete|terminal\/ticket|auth\/step-up)$/.test(pathname)) posts.push(pathname.replace(HOST_ID, "web-1").replace(/hosts\/[0-9A-Z]{26}/, "hosts/db-1"))
  })
  await page.route(/\/files\/list\?/, (route) => route.fulfill({ json: { ...filesDefault, path: "/" } }))
  await page.route(/\/files\/delete$/, (route) => route.fulfill({ status: 403, contentType: "application/problem+json", body: JSON.stringify({ type: "about:blank", title: "", status: 403, detail: "enter an authenticator code", code: "auth.step_up_required" }) }))
  const shells: string[] = []
  await page.routeWebSocket(/\/channels\/console\/terminal\?/, (ws) => {
    shells.push(ws.url().includes(HOST_ID) ? "web-1" : "db-1")
  })
  const code = page.getByRole("dialog", { name: "Enter your authenticator code" })
  const asked = async (what: string) => {
    await expect(code.getByText(what, { exact: true })).toBeVisible()
    await expect(code.getByLabel("Authenticator code")).toBeFocused()
  }
  const toConsole = async (host: string) => {
    await page.getByRole("button", { name: host, exact: true }).click()
    await page.getByRole("region", { name: host, exact: true }).getByRole("link", { name: "Console" }).click()
    await asked(`console.terminal.open on ${host}`)
    await page.keyboard.press("Escape")
    await expect(code).toHaveCount(0)
  }
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(url("/"))
  await toConsole("db-1")
  await toConsole("web-1")
  await page.getByRole("tab", { name: "Files" }).click()
  await page.getByRole("button", { name: "Actions for hosts", exact: true }).click()
  await page.getByRole("menuitem", { name: "Delete" }).click()
  await page.getByRole("dialog", { name: "Delete hosts" }).getByRole("button", { name: "Delete" }).click()
  await asked("console.file.delete on web-1")

  await page.goBack()
  await expect(page.getByRole("heading", { level: 1, name: "db-1" })).toBeVisible()
  await expect(page.getByRole("dialog")).toHaveCount(1)
  await asked("console.terminal.open on db-1")
  await page.keyboard.type("123456")
  await page.keyboard.press("Enter")
  await expect(page.getByRole("region", { name: "Terminal on db-1" }).getByText("Connected")).toBeVisible()
  expect(shells).toEqual(["db-1"])
  expect(posts).toEqual(["/api/v1/hosts/web-1/files/delete", "/api/v1/hosts/db-1/channels/console/terminal/ticket"])
})
