import { mkdirSync } from "node:fs"
import { expect, test, type Locator, type Page } from "@playwright/test"
import * as fx from "../src/modules/headscale/fixtures"
import { HOST_ID, mockApi } from "./fixtures"
import type { HeadscaleState } from "./headscale-fixtures"
import { axeScan, clipped, cutOff, escaping, overprinted, settle, squeezed } from "./page-checks"

// The Headscale pages in a browser: a server is deployed, repaired and removed and hosts are
// signed in to it at every viewport and theme of the UI profile, once by keyboard alone, and
// each screen is audited in each of its states for sideways scroll, cut text and WCAG 2.1 AA.
// A state is saved as m14-headscale-<state>-<width>-<theme>.png to SHOTS_DIR, or to the
// Playwright results.
const VIEWPORTS = [{ width: 375, height: 812 }, { width: 768, height: 1024 }, { width: 1440, height: 900 }] as const
const WIDE = VIEWPORTS[2]
const THEMES = ["light", "dark"] as const
const OUT = process.env.SHOTS_DIR ?? "node_modules/.playwright-results/headscale"
const TALLEST = 5000

const LIST = "/headscale"
const SERVER = `/headscale/${HOST_ID}`
const TAB = `/hosts/${HOST_ID}/tailscale`
const SIGN_IN = "/settings/sign-in"
const NAME = "hs.example.com"

test.describe.configure({ timeout: 300_000 })
test.use({ timezoneId: "UTC" })
test.beforeAll(() => void mkdirSync(OUT, { recursive: true }))

interface View {
  viewport: { width: number; height: number }
  theme: (typeof THEMES)[number]
}

function inEveryView(name: string, view: (page: Page, here: View) => Promise<void>) {
  for (const theme of THEMES) {
    for (const viewport of VIEWPORTS) test(`${name} ${viewport.width} ${theme}`, ({ page }) => view(page, { viewport, theme }))
  }
}

// begin sets what stays the same while a test opens one state after the other.
async function begin(page: Page, { viewport, theme }: View) {
  await page.clock.setFixedTime(fx.headscaleNow)
  await page.addInitScript((mode) => localStorage.setItem("mode", mode), theme)
  await page.setViewportSize(viewport)
}

// load opens a page until shown is there. When a network interface of the machine comes or
// goes, Chromium drops the requests under way, and the page can stay blank.
async function load(page: Page, path: string, shown: Locator) {
  await expect(async () => {
    await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}${path}`)
    await expect(shown).toBeVisible({ timeout: 10_000 })
  }).toPass({ timeout: 60_000 })
}

// open shows a page in a state. It gives the requests that nothing answers.
async function open(page: Page, path: string, state: HeadscaleState, shown: Locator): Promise<string[]> {
  const { unhandled } = await mockApi(page, { signedIn: true, headscale: state })
  await load(page, path, shown)
  return unhandled
}

const button = (within: Page | Locator, name: string | RegExp) => within.getByRole("button", { name, exact: typeof name === "string" })
const link = (within: Page | Locator, name: string) => within.getByRole("link", { name, exact: true })
// One that closes is there until its animation has ended.
const dialog = (page: Page, name: string) => page.getByRole("dialog", { name, exact: true }).and(page.locator("[data-state=open]"))
const heading = (page: Page, name: string) => page.getByRole("heading", { name, exact: true })
const toast = (page: Page, text: string) => page.locator(".dr-toast-title", { hasText: text })
const box = (form: Locator, name: string) => form.getByRole("checkbox", { name, exact: true })
const field = (form: Locator, name: string) => form.getByRole("combobox", { name, exact: true })
// The cross of a dialog is called Close as well.
const closeOf = (review: Locator) => review.locator(".dr-overlay-footer").getByRole("button", { name: "Close" })
const note = (page: Page) => page.getByRole("note")

const DEPLOY = "Deploy a Headscale server"
const ADD = `Add a host to ${NAME}`

async function choose(page: Page, item: string) {
  await button(page, `Actions for ${NAME}`).click()
  await page.getByRole("menuitem", { name: item, exact: true }).click()
}

async function pick(page: Page, form: Locator, name: string, option: string) {
  await field(form, name).click()
  await page.getByRole("option", { name: option, exact: true }).click()
  await expect(field(form, name)).toHaveText(option)
}

async function noDialog(page: Page) {
  await expect(page.locator("[role=dialog], [role=alertdialog]")).toHaveCount(0)
}

// apply applies the change that title names and closes it once it is done.
async function apply(page: Page, title: string, done: string) {
  const review = dialog(page, title)
  await button(review, "Apply").click()
  await expect(toast(page, done)).toBeVisible()
  await closeOf(review).click()
  await noDialog(page)
}

// ---- What people do

inEveryView("a server is deployed and hosts are signed in to it", async (page, here) => {
  await begin(page, here)
  const unhandled = await open(page, LIST, { list: "empty" }, page.getByText("No Headscale server"))
  await button(page, "Deploy server").click()
  const form = dialog(page, DEPLOY)
  await expect(field(form, "Host"), "the controller's host is proposed").toHaveText("web-1")
  await expect(link(form, "DNS records")).toHaveAttribute("href", "/cloudflare/dns")
  await pick(page, form, "Host", "web-3")
  await expect(form.getByText("Nginx Proxy Manager is not deployed on web-3.")).toBeVisible()
  await pick(page, form, "Host", "web-1")
  await button(form, "Review change").click()
  await expect(form.getByText("Enter a lower-case DNS name, such as hs.example.com.")).toBeVisible()
  await expect(form.getByLabel("Server name")).toBeFocused()
  await page.keyboard.type(NAME)
  await button(form, "Review change").click()
  const review = dialog(page, `Deploy ${NAME}`)
  await expect(review.getByLabel("Planned changes")).toContainText("container darkpanel-headscale")
  await button(review, "Apply").click()
  await expect(toast(page, `Headscale runs at https://${NAME}`)).toBeVisible()
  await expect(heading(page, NAME)).toBeVisible()
  expect(new URL(page.url()).pathname).toBe(SERVER)

  await button(page, "Add host").click()
  const add = dialog(page, ADD)
  await expect(add.getByText("Signs the host in with a key that works once. The server runs on web-1.")).toBeVisible()
  await expect(field(add, "Host")).toBeFocused()
  await expect(add.getByText("Tailscale SSH is on: the policy of this network decides who gets a shell.")).toBeVisible()
  await expect(box(add, "tag:server")).toBeChecked()
  await pick(page, add, "Host", "edge-1")
  await expect(add.getByText("Tailscale will be installed first.")).toBeVisible()
  await pick(page, add, "Host", "web-2")
  await button(add, "Review change").click()
  await button(dialog(page, `Add web-2 to ${NAME}`), "Apply").click()
  await expect(add.getByText("web-2 is in the network as web-2.tailnet.internal, 100.64.0.5.")).toBeVisible()
  await button(add, "Add another host").click()
  await field(add, "Host").click()
  await expect(page.getByRole("option", { name: "web-2: In this network" })).toBeDisabled()
  await page.keyboard.press("Escape")
  await button(add, "Cancel").click()
  await noDialog(page)
  expect(unhandled).toEqual([])
})

inEveryView("what fails leaves nothing behind and says why", async (page, here) => {
  await begin(page, here)
  await open(page, LIST, { list: "empty", fail: true }, page.getByText("No Headscale server"))
  await button(page, "Deploy server").click()
  const form = dialog(page, DEPLOY)
  await form.getByLabel("Server name").fill(NAME)
  await button(form, "Review change").click()
  const review = dialog(page, `Deploy ${NAME}`)
  await button(review, "Apply").click()
  await expect(review.getByText(/^Let's Encrypt did not issue a certificate for hs\.example\.com\. Its DNS record must point at this host/)).toBeVisible()
  await expect(review.getByText("Nothing was left behind.")).toBeVisible()
  await closeOf(review).click()
  await expect(form.getByLabel("Server name"), "the form comes back with what was typed").toHaveValue(NAME)

  await open(page, SERVER, { fail: true }, button(page, "Add host"))
  await button(page, "Add host").click()
  const add = dialog(page, ADD)
  await pick(page, add, "Host", "web-2")
  await button(add, "Review change").click()
  const join = dialog(page, `Add web-2 to ${NAME}`)
  await button(join, "Apply").click()
  await expect(join.getByText("web-2 is as it was before.")).toBeVisible()
})

// The states whose alert mends them with one button, and what the change is called.
const REPAIRS: [state: keyof typeof fx.servers, offer: string, title: string, done: string][] = [
  ["stopped", "Start", `Start ${NAME}`, `${NAME} runs again`],
  ["containerGone", "Start", `Start ${NAME}`, `${NAME} runs again`],
  ["off", "Enable", "Enable Headscale on web-1", "Darkpanel looks after the server on web-1 again"],
  ["websocketsOff", "Turn on WebSockets", `Turn on WebSockets for ${NAME}`, `WebSockets are on for ${NAME}`],
  ["unpublished", "Publish", `Publish ${NAME}`, `${NAME} is published`],
  ["lineMissing", "Add the line", `Add the line to the policy of ${NAME}`, "The line is in the policy"],
  ["keyRefused", "Renew key", `Renew the API key of ${NAME}`, `Darkpanel has a new API key of ${NAME}`],
]

inEveryView("what is wrong has its button", async (page, here) => {
  await begin(page, here)
  for (const [state, offer, title, done] of REPAIRS) {
    await open(page, SERVER, { server: state }, note(page))
    await button(page, offer).click()
    await apply(page, title, done)
    await expect(note(page), `${state} is mended`).toHaveCount(0)
    await expect(page.getByText("Running", { exact: true })).toBeVisible()
  }
  await open(page, SERVER, { server: "dns" }, note(page))
  await expect(link(page, "DNS records")).toHaveAttribute("href", "/cloudflare/dns")
  await button(page, "Check now").click()
  await expect(button(page, "Check now")).toBeVisible()

  // Behind a proxy of the admin's the page says what that has to do.
  await open(page, SERVER, { server: "websocketsOff", own: true }, note(page))
  await link(page, "What your proxy must forward").click()
  await expect(page.locator("#your-proxy")).toBeFocused()
  const proxy = page.getByRole("region", { name: "Your proxy" })
  await expect(proxy.getByLabel("Forward to", { exact: true })).toHaveValue("http://172.31.254.242:8080")
  await button(proxy, "Publish through Nginx Proxy Manager").click()
  await apply(page, `Publish ${NAME}`, `${NAME} is published`)
  await expect(proxy).toHaveCount(0)
  await choose(page, "Restart")
  await expect(dialog(page, `Restart ${NAME}`).getByText("The server restarts. That takes about two seconds.")).toBeVisible()
  await apply(page, `Restart ${NAME}`, `${NAME} was restarted`)
  await expect(button(page, `Actions for ${NAME}`)).toBeFocused()

  // A host that is offline keeps the last facts, and nothing can be changed.
  await open(page, SERVER, { server: "offline" }, note(page))
  await expect(page.getByText("As of 10:02")).toBeVisible()
  for (const name of ["Add host", `Actions for ${NAME}`]) await expect(button(page, name)).toBeDisabled()
})

inEveryView("a server is removed in two steps, and its data after it", async (page, here) => {
  await begin(page, here)
  const unhandled = await open(page, SERVER, {}, button(page, "Add host"))
  await choose(page, "Remove")
  const first = dialog(page, `Stop publishing ${NAME}`)
  await expect(first.getByText(/^Step 1 of 2\./)).toBeVisible()
  await button(first, "Apply").click()
  const title = `Remove the server ${NAME}`
  const form = dialog(page, title)
  await expect(form.getByText(/^Step 2 of 2\./)).toBeVisible()
  await expect(box(form, "Also delete the data")).not.toBeChecked()
  await button(form, "Review change").click()
  const last = dialog(page, title)
  await expect(button(last, "Apply")).toBeDisabled()
  await last.getByLabel(`Type ${NAME} to confirm`).fill(NAME)
  await button(last, "Apply").click()
  await expect(toast(page, "Headscale was removed from web-1")).toBeVisible()
  await expect(heading(page, "Headscale")).toBeVisible()

  await expect(page.getByText(`Data of ${NAME}, kept`)).toBeVisible()
  await button(page, `Use it: data of ${NAME}`).click()
  const deploy = dialog(page, DEPLOY)
  await expect(deploy.getByLabel("Server name")).toHaveValue(NAME)
  await expect(box(deploy, `Use the data of ${NAME}`)).toBeChecked()
  await page.keyboard.press("Escape")
  await noDialog(page)
  await button(page, `Delete data of ${NAME}`).click()
  const deletion = dialog(page, `Delete the data of ${NAME}`)
  await deletion.getByLabel("Type darkpanel-headscale-data to confirm").fill("darkpanel-headscale-data")
  await apply(page, `Delete the data of ${NAME}`, `The data of ${NAME} is deleted`)
  await expect(page.getByText("No Headscale server")).toBeVisible()
  expect(unhandled).toEqual([])

  await load(page, SERVER, page.getByText("web-1 runs no Headscale server."))
  await link(page, "All servers").click()
  await expect(heading(page, "Headscale")).toBeVisible()
})

inEveryView("the Tailscale tab and the sign-in card", async (page, here) => {
  await begin(page, here)
  await open(page, TAB, { node: "signedOut", hosts: "default" }, button(page, `Join ${NAME}`))
  await button(page, `Join ${NAME}`).click()
  const add = dialog(page, ADD)
  await expect(field(add, "Host")).toHaveText("web-1")
  await button(add, "Review change").click()
  await button(dialog(page, `Add web-1 to ${NAME}`), "Apply").click()
  await expect(add.getByText(/^web-1 is in the network as web-1\.tailnet\.internal/)).toBeVisible()
  await expect(button(add, "Add another host")).toHaveCount(0)
  await button(add, "Done").click()
  await noDialog(page)
  await expect(button(page, `Join ${NAME}`)).toHaveCount(0)
  await expect(link(page, NAME)).toHaveAttribute("href", SERVER)

  await page.getByRole("tab", { name: "Preferences" }).click()
  await expect(page.getByLabel("Control server (optional)")).toHaveAccessibleDescription("Empty means Tailscale.")

  // Only servers that this controller deployed are offered, and with several it asks which.
  await open(page, TAB, { node: "signedOut", list: "states" }, button(page, "Join a Headscale network"))
  await button(page, "Join a Headscale network").click()
  const several = page.getByRole("dialog", { name: /^Add a host to / })
  await expect(field(several, "Network"), "a server that does not answer is not proposed").toHaveText("lab.example.com")
  await field(several, "Network").click()
  await expect(page.getByRole("option", { name: NAME })).toHaveCount(0)
  await expect(page.getByRole("option", { name: "db.example.com: Host offline" })).toBeDisabled()
  await page.getByRole("option", { name: "spare.example.com", exact: true }).click()
  await expect(dialog(page, "Add a host to spare.example.com")).toBeVisible()

  await open(page, TAB, { node: "tailscale" }, page.getByLabel("Control server: Tailscale"))
  await open(page, SIGN_IN, { node: "headscale" }, page.getByText(`This host is in the network of ${NAME}.`))
  await expect(page.getByText("Its admin can name users freely, so sign-in by identity is refused.")).toBeVisible()
  await open(page, SIGN_IN, { node: "tailscale" }, page.getByRole("region", { name: "Tailscale identity" }))
  await expect(page.getByText(/^This host is in the network of /)).toHaveCount(0)
})

test("a member sees no Headscale entry, page, field or join, and the control server as text", async ({ page }) => {
  await begin(page, { viewport: WIDE, theme: "light" })
  await mockApi(page, { signedIn: true, m11: "operate", headscale: { node: "headscale", member: true } })
  await load(page, LIST, page.getByText("Only admins can see this page."))
  await expect(link(page, "Headscale")).toHaveCount(0)
  await load(page, TAB, page.getByLabel(`Control server: ${NAME}`))
  await expect(link(page, NAME)).toHaveCount(0)
  await page.getByRole("tab", { name: "Preferences" }).click()
  await expect(page.getByLabel("Auth key")).toBeVisible()
  await expect(page.getByLabel("Control server (optional)")).toHaveCount(0)
  await mockApi(page, { signedIn: true, m11: "operate", headscale: { node: "signedOut", member: true } })
  await load(page, TAB, page.getByLabel("Control server: Tailscale"))
  await expect(button(page, /^Join /)).toHaveCount(0)
})

// ---- The keyboard

// tabTo presses Tab until target has the focus, as a keyboard user reaches it.
async function tabTo(page: Page, target: Locator) {
  for (let i = 0; i < 80 && !(await target.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Tab")
  await expect(target).toBeFocused()
}

async function press(page: Page, target: Locator, key = "Enter") {
  await expect(target).toBeEnabled()
  await tabTo(page, target)
  await page.keyboard.press(key)
}

test("a server is deployed, a host added and the server removed by keyboard", async ({ page }) => {
  await begin(page, { viewport: WIDE, theme: "dark" })
  await open(page, LIST, { list: "empty" }, page.getByText("No Headscale server"))
  const deploy = button(page, "Deploy server")
  await press(page, deploy)
  const form = dialog(page, DEPLOY)
  await expect(field(form, "Host")).toBeFocused()
  await page.keyboard.press("Escape")
  await expect(deploy, "Escape leads back to the button that opened the form").toBeFocused()
  await page.keyboard.press("Enter")
  await tabTo(page, form.getByLabel("Server name"))
  await page.keyboard.type(NAME)
  const send = button(form, "Review change")
  await press(page, send)
  await expect(button(dialog(page, `Deploy ${NAME}`), "Apply")).toBeEnabled()
  await page.keyboard.press("Escape")
  await expect(send, "Escape closes one dialog at a time").toBeFocused()
  await page.keyboard.press("Enter")
  await press(page, button(dialog(page, `Deploy ${NAME}`), "Apply"))
  await expect(heading(page, NAME)).toBeVisible()

  const add = button(page, "Add host")
  await press(page, add)
  const join = dialog(page, ADD)
  await expect(field(join, "Host")).toBeFocused()
  await press(page, box(join, "tag:web"), "Space")
  await expect(box(join, "tag:web")).toBeChecked()
  await press(page, button(join, "Review change"))
  await press(page, button(dialog(page, `Add web-1 to ${NAME}`), "Apply"))
  await press(page, button(join, "Done"))
  await noDialog(page)
  await expect(add, "the focus is back where the host was asked for").toBeFocused()

  const menu = button(page, `Actions for ${NAME}`)
  await press(page, menu)
  await expect(page.getByRole("menuitem", { name: "Restart" })).toBeFocused()
  await page.keyboard.press("ArrowDown")
  await expect(page.getByRole("menuitem", { name: "Remove" })).toBeFocused()
  await page.keyboard.press("Enter")
  await press(page, button(dialog(page, `Stop publishing ${NAME}`), "Apply"))
  const removal = dialog(page, `Remove the server ${NAME}`)
  await expect(box(removal, "Also delete the data")).toBeFocused()
  await page.keyboard.press("Escape")
  await noDialog(page)
  await expect(menu, "the focus goes back to the menu").toBeFocused()
})

// ---- Every state

const HANG = "hang"
const busy = { status: 503, contentType: "application/json", body: JSON.stringify({ type: "about:blank", title: "Unavailable", status: 503, detail: "The controller is busy; try again", code: "unavailable" }) }

// read leaves the read of an action without an answer from now on, or refuses it.
async function read(page: Page, action: string, reply: typeof HANG | typeof busy) {
  await page.route(`**/actions/${action}/v1/read`, (route) => (reply === HANG ? undefined : route.fulfill(reply)))
}

// shoot audits the page as it stands and saves it. The shell scrolls inside its own
// container, so a page without a dialog is shown in a window as tall as its content.
async function shoot(page: Page, { viewport, theme }: View, state: string) {
  const name = `m14-headscale-${state}-${viewport.width}-${theme}`
  await settle(page)
  expect.soft(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), `${name}: no sideways page scroll`).toBe(true)
  expect.soft(await escaping(page), `${name}: nothing runs past the viewport outside a scroll box`).toEqual([])
  expect.soft(await cutOff(page), `${name}: no table is wider than its frame`).toEqual([])
  expect.soft(await clipped(page), `${name}: text stays inside its cell`).toEqual([])
  expect.soft(await overprinted(page), `${name}: no text runs over the next table cell`).toEqual([])
  expect.soft(await squeezed(page), `${name}: no table column is squeezed below 12 characters a line`).toEqual([])
  expect.soft(await axeScan(page), `${name}: axe finds no WCAG 2.1 AA violation`).toEqual([])
  const tall = await page.evaluate(() => {
    let el: Element | null = document.querySelector("[role=dialog], [role=menu]") === null ? document.querySelector("main") : null
    while (el !== null && !/auto|scroll/.test(getComputedStyle(el).overflowY)) el = el.parentElement
    return el === null ? 0 : el.scrollHeight + (window.innerHeight - el.clientHeight)
  })
  if (tall > viewport.height) {
    await page.setViewportSize({ width: viewport.width, height: Math.min(tall, TALLEST) })
    await settle(page)
  }
  await page.screenshot({ path: `${OUT}/${name}.png`, animations: "disabled" })
  await page.setViewportSize(viewport)
}

inEveryView("every state of the servers", async (page, here) => {
  const shot = (state: string) => shoot(page, here, `servers-${state}`)
  await begin(page, here)
  for (const [state, reply, shown] of [["loading", HANG, page.getByRole("status", { name: "Loading the servers" })], ["error", busy, button(page, "Retry")]] as const) {
    await mockApi(page, { signedIn: true, headscale: {} })
    await read(page, "headscale.server.list", reply)
    await load(page, LIST, shown)
    await shot(state)
  }
  await open(page, LIST, { list: "empty" }, page.getByText("No Headscale server"))
  await shot("empty")
  for (const list of ["one", "kept", "states", "worst"] as const) {
    await open(page, LIST, { list }, page.getByRole("table", { name: "Servers" }))
    await shot(list)
  }
})

inEveryView("every state of the deploy dialog", async (page, here) => {
  const shot = (state: string) => shoot(page, here, `deploy-${state}`)
  await begin(page, here)
  const form = dialog(page, DEPLOY)
  const begun = async (state: HeadscaleState) => {
    await open(page, LIST, { list: "empty", ...state }, page.getByText("No Headscale server"))
    await button(page, "Deploy server").click()
    await expect(field(form, "Host")).toHaveText("web-1")
  }
  await begun({})
  await shot("form")
  await field(form, "Host").click()
  await expect(page.getByRole("option", { name: "db-1: Offline" })).toBeVisible()
  await shot("hosts")
  await page.getByRole("option", { name: "web-3", exact: true }).click()
  await expect(form.getByText("Nginx Proxy Manager is not deployed on web-3.")).toBeVisible()
  await shot("no-npm")
  await pick(page, form, "Host", "web-2")
  await expect(form.getByText("Nobody has confirmed that web-2 can be reached from the internet.")).toBeVisible()
  await shot("not-public")
  await pick(page, form, "Publish through", "My own proxy on this host")
  await box(form, "Change the ending of device names").click()
  await shot("own-proxy")
  await form.getByLabel("Device names end in").fill("tailnet")
  await button(form, "Review change").click()
  await expect(form.getByText("Enter a lower-case DNS name, such as tailnet.internal.")).toBeVisible()
  await shot("errors")
  await begun({ without: "kept" })
  await form.getByRole("checkbox", { name: "Use the data of old.example.com" }).click()
  await expect(form.getByLabel("Server name")).toHaveValue("old.example.com")
  await shot("kept")
  await form.getByLabel("Server name").fill(NAME)
  await expect(form.getByText("It belongs to the server old.example.com.")).toBeVisible()
  await shot("kept-of-another")
  await begun({ without: "newer" })
  await expect(form.getByText("Headscale 0.31.0 wrote it, and this release of Darkpanel runs 0.29.9.")).toBeVisible()
  await shot("kept-newer")

  const review = dialog(page, `Deploy ${NAME}`)
  await begun({ fail: true })
  await form.getByLabel("Server name").fill(NAME)
  await button(form, "Review change").click()
  await expect(button(review, "Apply")).toBeEnabled()
  await shot("plan")
  // The change runs on until the controller says otherwise.
  await page.route("**/api/v1/changes/*", () => undefined)
  await button(review, "Apply").click()
  await expect(review.getByText("Starting Headscale, then requesting the certificate.")).toBeVisible()
  await shot("running")
  await begun({ fail: true })
  await page.unroute("**/api/v1/changes/*")
  await form.getByLabel("Server name").fill(NAME)
  await button(form, "Review change").click()
  await button(review, "Apply").click()
  await expect(review.getByText("Nothing was left behind.")).toBeVisible()
  await shot("failed")
})

// The states that a proxy of the admin's changes something about.
const OWN = ["fine", "websocketsOff", "badGateway", "expired"] as const

inEveryView("every state of a server", async (page, here) => {
  const shot = (state: string) => shoot(page, here, `server-${state}`)
  await begin(page, here)
  for (const [state, reply, shown] of [["loading", HANG, page.getByRole("status", { name: "Loading the server" })], ["error", busy, button(page, "Retry")]] as const) {
    await mockApi(page, { signedIn: true, headscale: {} })
    await read(page, "headscale.server.list", reply)
    await read(page, "headscale.server.status", reply)
    await load(page, SERVER, shown)
    await shot(state)
  }
  await open(page, SERVER, { list: "empty" }, page.getByText("web-1 runs no Headscale server."))
  await shot("none")
  for (const server of Object.keys(fx.servers) as (keyof typeof fx.servers)[]) {
    await open(page, SERVER, { server }, heading(page, NAME))
    await shot(server)
  }
  for (const server of OWN) {
    await open(page, SERVER, { server, own: true }, page.getByRole("region", { name: "Your proxy" }))
    await shot(`${server}-own-proxy`)
  }
  await open(page, SERVER, { own: true }, button(page, "Add host"))
  await choose(page, "Remove")
  await expect(dialog(page, `Remove the server ${NAME}`)).toBeVisible()
  await shot("remove")
})

inEveryView("every state of the dialog that adds a host", async (page, here) => {
  const shot = (state: string) => shoot(page, here, `add-host-${state}`)
  await begin(page, here)
  const add = dialog(page, ADD)
  await mockApi(page, { signedIn: true, headscale: {} })
  await read(page, "headscale.host.list", HANG)
  await load(page, SERVER, button(page, "Add host"))
  await button(page, "Add host").click()
  await expect(add.getByText("Asking the hosts, up to 10 s")).toBeVisible()
  await shot("loading")
  for (const [state, hosts, policy, shown] of [
    ["default", "default", "tags", add.getByText("This host runs the controller.")],
    ["none", "none", "first", add.getByText("No host can be added")],
    ["no-tags", "default", "noTags", add.getByText("The policy names no tag. Add one to its tagOwners first.")],
    ["worst", "worst", "worst", add.getByRole("checkbox").first()],
  ] as const) {
    await open(page, SERVER, { hosts, policy }, button(page, "Add host"))
    await button(page, "Add host").click()
    await expect(shown).toBeVisible()
    await shot(state)
  }
  await open(page, SERVER, {}, button(page, "Add host"))
  await button(page, "Add host").click()
  await field(add, "Host").click()
  await expect(page.getByRole("option", { name: "web-5: Tailscale is still starting" })).toBeVisible()
  await shot("hosts")
  await page.getByRole("option", { name: "web-2", exact: true }).click()
  await button(add, "Review change").click()
  await button(dialog(page, `Add web-2 to ${NAME}`), "Apply").click()
  await expect(button(add, "Add another host")).toBeVisible()
  await shot("joined")
  await open(page, SERVER, { fail: true }, button(page, "Add host"))
  await button(page, "Add host").click()
  await pick(page, add, "Host", "web-2")
  await button(add, "Review change").click()
  await button(dialog(page, `Add web-2 to ${NAME}`), "Apply").click()
  await expect(page.getByText("web-2 is as it was before.")).toBeVisible()
  await shot("failed")
})

inEveryView("the control server on the pages of others", async (page, here) => {
  const shot = (state: string) => shoot(page, here, `tailscale-${state}`)
  await begin(page, here)
  await open(page, TAB, { node: "headscale" }, link(page, NAME))
  await shot("control-server")
  await page.getByRole("tab", { name: "Preferences" }).click()
  await expect(page.getByLabel("Control server (optional)")).toBeVisible()
  await shot("login")
  await open(page, TAB, { node: "elsewhere" }, page.getByLabel("Control server: hs.other.example"))
  await shot("control-server-elsewhere")
  await open(page, TAB, { node: "signedOut" }, button(page, `Join ${NAME}`))
  await shot("join-one")
  await open(page, TAB, { node: "signedOut", list: "states" }, button(page, "Join a Headscale network"))
  await shot("join-several")
  await button(page, "Join a Headscale network").click()
  await expect(page.getByRole("combobox", { name: "Network" })).toBeVisible()
  await shot("join-several-dialog")
  await open(page, SIGN_IN, { node: "headscale" }, page.getByText(`This host is in the network of ${NAME}.`))
  await shot("sign-in")
})
