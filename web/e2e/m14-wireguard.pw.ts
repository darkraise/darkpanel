import { mkdirSync, readFileSync } from "node:fs"
import { expect, test, type Locator, type Page } from "@playwright/test"
import type { Host } from "../src/api/types"
import * as fx from "../src/modules/wireguard/fixtures"
import { HOST_ID, mockApi } from "./fixtures"
import { axeScan, clipped, cutOff, escaping, overprinted, settle, squeezed } from "./page-checks"
import type { WireguardState } from "./wireguard-fixtures"
import { discardForm } from "./forms"

// The WireGuard pages in a browser: networks, hosts and devices are added, changed and
// removed at every viewport and theme of the UI profile, once by keyboard alone, and each
// screen is audited in each of its states for sideways scroll, cut text and WCAG 2.1 AA.
// A state is saved as <state>-<width>-<theme>.png to SHOTS_DIR, or to the Playwright
// results.
const VIEWPORTS = [{ width: 375, height: 812 }, { width: 768, height: 1024 }, { width: 1440, height: 900 }] as const
const WIDE = VIEWPORTS[2]
const THEMES = ["light", "dark"] as const
const OUT = process.env.SHOTS_DIR ?? "node_modules/.playwright-results/wireguard"
const TALLEST = 5000

const LIST = "/wireguard"
const OFFICE = "/wireguard/office"
const WORST = `/wireguard/${fx.networks.worst.network.name}`
const TAB = `/hosts/${HOST_ID}/wireguard`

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
  await page.clock.setFixedTime(fx.wireguardNow)
  await page.addInitScript((mode) => localStorage.setItem("mode", mode), theme)
  await page.setViewportSize(viewport)
}

// become answers from now on as state says. web-1 has the WireGuard tab. It gives the
// requests that nothing answers.
async function become(page: Page, state: WireguardState, enabled = true): Promise<string[]> {
  const module = { id: "wireguard", version: 1, enabled, available: true, reason: null, checkedAt: fx.wireguardNow }
  const editHost = (h: Host): Host => (h.id === HOST_ID ? { ...h, modules: [...h.modules, module] } : h)
  return (await mockApi(page, { signedIn: true, wireguard: state, editHost })).unhandled
}

// load opens a page until shown is there. When a network interface of the machine comes
// or goes, Chromium drops the requests under way, and the page can stay blank.
async function load(page: Page, path: string, shown: Locator) {
  await expect(async () => {
    await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}${path}`)
    await expect(shown).toBeVisible({ timeout: 10_000 })
  }).toPass({ timeout: 60_000 })
}

async function open(page: Page, path: string, state: WireguardState, shown: Locator): Promise<string[]> {
  const unhandled = await become(page, state)
  await load(page, path, shown)
  return unhandled
}

const button = (within: Page | Locator, name: string | RegExp) => within.getByRole("button", { name, exact: typeof name === "string" })
// One that closes is there until its animation has ended.
const dialog = (page: Page, name: string) => page.getByRole("dialog", { name, exact: true }).and(page.locator("[data-state=open]"))
const heading = (page: Page, name: string) => page.getByRole("heading", { name, exact: true })
const toast = (page: Page, text: string) => page.locator(".dr-toast-title", { hasText: text })
const box = (form: Locator, name: string | RegExp) => form.getByRole("checkbox", { name, exact: typeof name === "string" })
// The cross of a dialog is called Close as well.
const closeOf = (review: Locator) => review.locator(".dr-overlay-footer").getByRole("button", { name: "Close" })

async function choose(page: Page, of: string, item: string) {
  await button(page, `Actions for ${of}`).click()
  await page.getByRole("menuitem", { name: item, exact: true }).click()
  await expect(page.locator("[role=menu]")).toHaveCount(0)
}

async function pick(page: Page, form: Locator, field: string, option: string) {
  const picker = form.getByRole("combobox", { name: field, exact: true })
  await picker.click()
  await page.getByRole("option", { name: option, exact: true }).click()
  await expect(picker).toHaveText(option)
  // A list that closes takes the focus back once its animation has ended.
  await expect(page.locator("[role=listbox]")).toHaveCount(0)
}

async function noDialog(page: Page) {
  await expect(page.locator("[role=dialog], [role=alertdialog]")).toHaveCount(0)
}

// apply applies the change that title names and closes it once it is done.
async function apply(page: Page, title: string, done: string) {
  const review = dialog(page, title)
  await button(review, /^(Apply|Delete|Remove)$/).click()
  await expect(toast(page, done)).toBeVisible()
  await closeOf(review).click()
  await noDialog(page)
}

// ---- What people do

inEveryView("a network is made and gets a host and a device", async (page, here) => {
  await begin(page, here)
  const unhandled = await open(page, LIST, { list: "empty", network: "settingUp", refuse: true }, page.getByText("No networks yet"))
  await button(page, "Create network").click()
  const create = dialog(page, "Create a network")
  await create.getByLabel("Name", { exact: true }).fill("office")
  await expect(create.getByText("Also the name of the interface: wg-office")).toBeVisible()
  await expect(create.getByText("WireGuard is not loaded on the machine this container runs on")).toBeVisible()
  await expect(box(create, "db-1")).toBeDisabled()
  for (const host of ["home-1", "web-1", "web-2"]) await box(create, host).click()
  await expect(create.getByRole("group", { name: "Address of web-1" }).getByRole("combobox")).toHaveText("203.0.113.7, its own address")
  await button(create, "Review change").click()
  for (const host of ["home-1", "web-2"]) {
    await expect(create.getByText(fx.refusals[fx.hostIdOf(host)]!)).toBeVisible()
    await expect(box(create, host)).toHaveAttribute("aria-invalid", "true")
  }
  await expect(box(create, "home-1"), "the first refused host has the focus").toBeFocused()
  for (const host of ["home-1", "web-2"]) await box(create, host).click()
  await button(create, "Review change").click()
  const review = dialog(page, "Create the network office")
  await expect(review.getByLabel("Planned changes")).toContainText("network office, 10.83.7.0/24, 51820/udp, MTU 1420")
  await button(review, "Apply").click()

  await expect(toast(page, "Network office created")).toBeVisible()
  await expect(heading(page, "office")).toBeVisible()
  expect(new URL(page.url()).pathname).toBe(OFFICE)
  await expect(page.getByText("2 of 3 hosts ready")).toBeVisible()
  expect(unhandled).toEqual([])
  const rest = await become(page, { network: "noDevices" })
  await expect(page.getByText("2 of 3 hosts ready"), "the page follows its hosts").toHaveCount(0, { timeout: 15_000 })
  await expect(page.getByText("Up to date")).toHaveCount(2)

  await button(page, "Add host").click()
  const host = dialog(page, "Add a host")
  await expect(host.getByRole("combobox", { name: "Host", exact: true })).toBeFocused()
  await expect(host.getByText("Works only if 51820/udp is passed on to this host.")).toBeVisible()
  await pick(page, host, "Host", "home-4")
  await expect(host.getByRole("combobox", { name: "Other hosts reach it at" })).toHaveText("Nowhere: it only connects to others")
  await pick(page, host, "Host", "web-4")
  await expect(host.getByRole("combobox", { name: "Other hosts reach it at" })).toHaveText("203.0.113.40, its own address")
  await button(host, "Review change").click()
  await apply(page, "Add web-4 to office", "web-4 joins office")
  await expect(button(page, "Add host")).toBeFocused()

  await button(page, "Add device").click()
  const device = dialog(page, "Add a device")
  await device.getByLabel("Name", { exact: true }).fill("phone")
  await box(device, "web-1").click()
  await button(device, "Review change").click()
  await button(dialog(page, "Add phone to office"), "Apply").click()
  const config = dialog(page, "Configuration of phone")
  await expect(config.getByText("Scan or copy it now. It is not shown again.")).toBeVisible()
  await expect(config.getByRole("img", { name: "QR code of the configuration of phone" })).toBeVisible()
  const download = page.waitForEvent("download")
  await button(config, "Download office.conf").click()
  const file = await download
  expect(file.suggestedFilename()).toBe("office.conf")
  expect(readFileSync(await file.path(), "utf8")).toBe(fx.devicesAdded.oneHost.config)
  await button(config, "Done").click()
  await noDialog(page)
  await expect(page.getByText("Never connected", { exact: true })).toBeVisible()
  expect(rest).toEqual([])
})

const PUT_BACK = "Put the rules back on web-2"
const STEPS: [state: keyof typeof fx.networks, line: string | RegExp, step: string, title: string][] = [
  ["refused", /^web-2 refused the change\. Next try at 15:02\.$/, "Try again: web-2", "Try again on web-2"],
  ["firewallRefused", /^The firewall of web-2 refused the rule for 51820\/udp\. Next try at 15:02\.$/, "Try again: web-2", "Try again on web-2"],
  ["anotherKey", /^web-2 uses another key than Darkpanel knows\. It is taken over in 19 h\.$/, "Try again: web-2", "Try again on web-2"],
  ["undone", /^Something on web-2 undoes what Darkpanel sets up there\. Next try at 15:02\.$/, "Try again: web-2", "Try again on web-2"],
  ["ruleDeleted", "The rule for 51820/udp was deleted on web-2.", "Put it back: web-2", PUT_BACK],
  ["anotherAddress", "The others reach web-2 at 198.51.100.9:51820.", "Use it: web-2", "Change the address of web-2"],
  ["smallerMtu", "web-3 needs an MTU of 1370 or less.", "Change it: web-3", "Change the MTU of office"],
]
const LINKS: [link: string, to: string][] = [
  ["Turn it on: web-3", `/hosts/${fx.hostIdOf("web-3")}/wireguard`],
  ["Update its agent: home-1", `/hosts/${fx.hostIdOf("home-1")}`],
  ["Open the host: home-2", `/hosts/${fx.hostIdOf("home-2")}`],
]

inEveryView("what is wrong has its step", async (page, here) => {
  await begin(page, here)
  for (const [state, line, step, title] of STEPS) {
    await open(page, OFFICE, { network: state }, page.getByText(line))
    await button(page, step).click()
    await button(dialog(page, title), "Apply").click()
    await expect(dialog(page, title).getByTestId("change-done")).toBeVisible()
  }
  await open(page, OFFICE, { network: "waiting" }, page.getByText("WireGuard is turned off on web-3."))
  for (const [link, to] of LINKS) await expect(page.getByRole("link", { name: link })).toHaveAttribute("href", to)

  // The sheet of a host says the same of it, and stays below the change.
  await open(page, OFFICE, { network: "refused" }, button(page, "web-2"))
  await button(page, "web-2").click()
  const sheet = dialog(page, "web-2 in office")
  await expect(sheet.getByText("web-2 has not taken the last change yet").first()).toBeVisible()
  await button(sheet, "Try again: web-2").click()
  await expect(button(dialog(page, "Try again on web-2"), "Apply")).toBeEnabled()
  await page.keyboard.press("Escape")
  await expect(dialog(page, "Try again on web-2")).toHaveCount(0)
  await expect(sheet).toBeVisible()
  await page.keyboard.press("Escape")
  await noDialog(page)
  await expect(button(page, "web-2")).toBeFocused()

  // A new key or address is given to copy.
  await open(page, OFFICE, { network: "deviceStates" }, page.getByText("Needs the new key of web-1"))
  await expect(page.getByText("web-3 still lets it in")).toBeVisible()
  await choose(page, "desktop", "What to change")
  const values = dialog(page, "What to change on desktop")
  await expect(values.getByLabel("Public key of web-1", { exact: true })).toHaveValue(fx.networks.deviceStates.members[0]!.publicKey)
  await expect(values.getByText("Replace the public key of web-1 in the device's configuration.")).toBeVisible()
  await button(values, "Done").click()
  await expect(button(page, "Actions for desktop")).toBeFocused()
})

inEveryView("hosts, devices and the network are changed and removed", async (page, here) => {
  await begin(page, here)
  const unhandled = await open(page, OFFICE, {}, heading(page, "office"))
  await choose(page, "web-2", "Change address")
  const address = dialog(page, "Address of web-2")
  await expect(address.getByRole("combobox", { name: "Other hosts reach it at" })).toHaveText("203.0.113.25, its own address")
  await pick(page, address, "Other hosts reach it at", "Another address")
  await button(address, "Review change").click()
  await expect(address.getByText("Enter an address other machines can use, such as 203.0.113.7.")).toBeVisible()
  await expect(address.getByLabel("Address", { exact: true })).toBeFocused()
  await page.keyboard.type("198.51.100.9:51999")
  await button(address, "Review change").click()
  await apply(page, "Change the address of web-2", "The address of web-2 is changed")

  await choose(page, "office", "Settings")
  const settings = dialog(page, "Settings of office")
  await box(settings, "Hosts may reach every port of each other").click()
  await settings.getByLabel("MTU", { exact: true }).fill("9000")
  await button(settings, "Review change").click()
  await expect(settings.getByText("Enter an MTU from 1280 to 1420.")).toBeVisible()
  await settings.getByLabel("MTU", { exact: true }).fill("1380")
  await button(settings, "Review change").click()
  await apply(page, "Change the settings of office", "Settings of office changed")

  await choose(page, "phone", "Remove")
  await apply(page, "Remove phone from office", "phone removed")
  await expect(page.getByText("web-1 still lets it in")).toBeVisible()
  await choose(page, "web-2", "Remove")
  await apply(page, "Remove web-2 from office", "web-2 leaves office")
  await expect(button(page, "Actions for web-2")).toHaveCount(0)
  await expect(button(page, "Add host"), "the focus does not go with the row").toBeFocused()

  await choose(page, "office", "Delete network")
  const deletion = dialog(page, "Delete the network office")
  await expect(button(deletion, "Delete")).toBeDisabled()
  await deletion.getByLabel("Type office to confirm").fill("office")
  await button(deletion, "Delete").click()
  await expect(toast(page, "Network office deleted")).toBeVisible()
  await expect(heading(page, "WireGuard")).toBeVisible()
  await expect(page.getByRole("link", { name: "office", exact: true })).toHaveCount(0)
  await expect(heading(page, "Still to be removed")).toBeVisible()
  await choose(page, "test on web-3", "Try again")
  await apply(page, "Try again to remove test from web-3", "web-3 is told again")
  expect(unhandled).toEqual([])

  // Somebody else has the page of a network that is deleted.
  await open(page, OFFICE, { network: "settingUp" }, heading(page, "office"))
  await become(page, { network: "worst" })
  await expect(page.getByText("There is no network office")).toBeVisible({ timeout: 30_000 })
  await expect(button(page, "Add host")).toHaveCount(0)
  await page.getByRole("link", { name: "Go to WireGuard" }).click()
  await expect(heading(page, "WireGuard")).toBeVisible()
})

inEveryView("what the network carries is not cut off unasked", async (page, here) => {
  await begin(page, here)
  await open(page, OFFICE, { agentPath: true, lockout: true }, heading(page, "office"))
  await choose(page, "web-2", "Remove")
  const removal = dialog(page, "Remove web-2 from office")
  await expect(removal.getByText(/^web-2 reaches the controller through the network office, and this change would cut it off/)).toBeVisible()
  await expect(button(removal, "Remove")).toBeDisabled()
  await page.keyboard.press("Escape")
  await noDialog(page)

  await choose(page, "phone", "Remove")
  const review = dialog(page, "Remove phone from office")
  await expect(review.getByText("You use the panel from 10.83.7.130, through this network. This change ends that.")).toBeVisible()
  await expect(button(review, "Remove")).toBeDisabled()
  await box(review, "Override wireguard.lockout").click()
  await apply(page, "Remove phone from office", "phone removed")
})

inEveryView("the tab of a host", async (page, here) => {
  await begin(page, here)
  const unhandled = await open(page, TAB, {}, heading(page, "Not part of a network here"))
  await expect(page.getByText("wg0, port 51821, 3 peers")).toBeVisible()
  await expect(page.getByRole("link", { name: "Open network office" })).toHaveAttribute("href", OFFICE)
  await button(page, "Remove old-site").click()
  await apply(page, "Remove the network old-site", "old-site is being removed")
  await become(page, { held: "empty" })
  await button(page, "Check now").click()
  await expect(page.getByText("Not in a network")).toBeVisible()
  // The host page of this mock has no answer for what other modules read.
  expect(unhandled.filter((u) => u.includes("wireguard"))).toEqual([])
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

test("a network is made, a device added and a host removed by keyboard", async ({ page }) => {
  await begin(page, { viewport: WIDE, theme: "dark" })
  await open(page, LIST, {}, button(page, "Create network"))
  await press(page, button(page, "Create network"))
  const create = dialog(page, "Create a network")
  await expect(create.getByLabel("Name", { exact: true })).toBeFocused()
  await page.keyboard.press("Escape")
  await expect(button(page, "Create network"), "Escape leads back to the button that opened the form").toBeFocused()
  await page.keyboard.press("Enter")
  await expect(create.getByLabel("Name", { exact: true })).toBeFocused()
  await page.keyboard.type("office")
  await press(page, box(create, "web-1"), "Space")
  await expect(box(create, "web-1")).toBeChecked()
  const send = button(create, "Review change")
  await press(page, send)
  await expect(button(dialog(page, "Create the network office"), "Apply")).toBeEnabled()
  await page.keyboard.press("Escape")
  await expect(send, "Escape closes one dialog at a time").toBeFocused()
  await page.keyboard.press("Enter")
  await press(page, button(dialog(page, "Create the network office"), "Apply"))
  await expect(heading(page, "office")).toBeVisible()

  const add = button(page, "Add device")
  await press(page, add)
  const device = dialog(page, "Add a device")
  await expect(device.getByLabel("Name", { exact: true })).toBeFocused()
  await page.keyboard.type("watch")
  await press(page, box(device, "web-1"), "Space")
  await press(page, button(device, "Review change"))
  await press(page, button(dialog(page, "Add watch to office"), "Apply"))
  const config = dialog(page, "Configuration of watch")
  await expect(button(config, "Copy: Configuration")).toBeFocused()
  await page.keyboard.press("Escape")
  await expect(button(page, "Keep open")).toBeFocused()
  await page.keyboard.press("Enter")
  await expect(page.getByRole("alertdialog")).toHaveCount(0)
  await press(page, button(config, "Done"))
  await expect(add, "the focus is back where the device was asked for").toBeFocused()

  const menu = button(page, "Actions for web-2")
  await press(page, menu)
  await expect(page.getByRole("menuitem", { name: "Change address" })).toBeFocused()
  await page.keyboard.press("ArrowDown")
  await expect(page.getByRole("menuitem", { name: "Remove" })).toBeFocused()
  await page.keyboard.press("Enter")
  const removal = dialog(page, "Remove web-2 from office")
  await press(page, button(removal, "Remove"))
  await expect(removal.getByTestId("change-done")).toBeVisible()
  await press(page, closeOf(removal))
  await expect(menu).toHaveCount(0)
  await expect(button(page, "Add host"), "the focus does not go with the row").toBeFocused()

  await page.keyboard.press("Enter")
  await expect(dialog(page, "Add a host").getByRole("combobox", { name: "Host", exact: true })).toBeFocused()
  await page.keyboard.press("Escape")
  await expect(button(page, "Add host")).toBeFocused()

  await press(page, button(page, "web-1"))
  await expect(dialog(page, "web-1 in office")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(button(page, "web-1")).toBeFocused()
})

test("the private key of a device is gone with its dialog, which asks before it closes", async ({ page }) => {
  await begin(page, { viewport: WIDE, theme: "light" })
  await open(page, LIST, {}, heading(page, "WireGuard"))
  await page.getByRole("link", { name: "office", exact: true }).click()
  await button(page, "Add device").click()
  const device = dialog(page, "Add a device")
  await device.getByLabel("Name", { exact: true }).fill("watch")
  await button(device, "Change address of home-2").click()
  await button(dialog(page, "Address of home-2"), "Cancel").click()
  await box(device, "web-1").click()
  await button(device, "Review change").click()
  await button(dialog(page, "Add watch to office"), "Apply").click()
  const config = dialog(page, "Configuration of watch")
  const key = /PrivateKey = (.*)/.exec(fx.devicesAdded.oneHost.config)![1]!
  await expect(config.getByText(key)).toBeVisible()

  const question = page.getByRole("alertdialog", { name: "Close without saving?" })
  const back = () => page.evaluate(() => history.back())
  async function search() {
    await page.keyboard.press("Control+k")
    await page.getByRole("option", { name: "Monitors" }).click()
  }
  for (const close of [() => button(config, "Close").click(), () => page.mouse.click(5, 5), () => page.keyboard.press("Escape"), back, back, search]) {
    await close()
    await expect(question.getByText("It cannot be shown again.")).toBeVisible()
    await button(question, "Keep open").click()
    await expect(question).toHaveCount(0)
    await expect(config.getByText(key)).toBeVisible()
  }
  await expect(page).toHaveURL(new RegExp(`${OFFICE}$`))
  await button(config, "Close").click()
  await button(question, "Close").click()
  await noDialog(page)
  expect(await page.content()).not.toContain(key)
  expect(page.url()).not.toContain(key)
  expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, history.state]))).not.toContain(key)
  await page.goBack()
  await expect(heading(page, "WireGuard")).toBeVisible()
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
  const name = `${state}-${viewport.width}-${theme}`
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

inEveryView("every state of the networks", async (page, here) => {
  const shot = (state: string) => shoot(page, here, state)
  await begin(page, here)
  for (const [state, reply, shown] of [["loading", HANG, page.getByRole("status", { name: "Loading the networks" })], ["error", busy, button(page, "Retry")]] as const) {
    await become(page, {})
    await read(page, "wireguard.network.list", reply)
    await load(page, LIST, shown)
    await shot(`networks-${state}`)
  }
  await open(page, LIST, { list: "empty" }, page.getByText("No networks yet"))
  await shot("networks-empty")
  await open(page, LIST, { list: "worst" }, heading(page, "Still to be removed"))
  await shot("networks-worst")
  await open(page, LIST, {}, heading(page, "Still to be removed"))
  await shot("networks-default")

  const create = dialog(page, "Create a network")
  for (const hosts of ["default", "none", "worst"] as const) {
    await open(page, LIST, { hosts, refuse: true }, button(page, "Create network"))
    await button(page, "Create network").click()
    await expect(hosts === "none" ? create.getByText("No host can be added") : box(create, hosts === "worst" ? /^web-01-/ : "web-1")).toBeVisible()
    await shot(`create-${hosts}`)
  }
  await open(page, LIST, { refuse: true }, button(page, "Create network"))
  await button(page, "Create network").click()
  await create.getByLabel("Name", { exact: true }).fill("office")
  for (const host of ["home-1", "web-1", "web-2"]) await box(create, host).click()
  await pick(page, create.getByRole("group", { name: "Address of web-1" }), "Reached at", "Another address")
  await create.getByLabel("Address", { exact: true }).fill("203.0.113.99")
  await box(create, "Choose the address range or the port").click()
  await shot("create-own")
  await button(create, "Review change").click()
  await expect(box(create, "home-1")).toBeFocused()
  await shot("create-refused")
  await become(page, {})
  await read(page, "wireguard.host.list", HANG)
  await load(page, LIST, button(page, "Create network"))
  await button(page, "Create network").click()
  await expect(create.getByText("Asking the hosts, up to 10 s")).toBeVisible()
  await shot("create-loading")
})

// The networks with a state of their own page; the others show in a sheet or a form.
const PAGES = ["settingUp", "connected", "noAddress", "waiting", "silent", "refused", "undone", "firewallRefused", "anotherKey", "ruleDeleted", "anotherAddress", "smallerMtu", "exceptions", "down", "oneHost", "noDevices", "deviceStates"] as const

inEveryView("every state of a network", async (page, here) => {
  const shot = (state: string) => shoot(page, here, state)
  await begin(page, here)
  for (const [state, reply, shown] of [["loading", HANG, page.getByRole("status", { name: "Loading the network" })], ["error", busy, button(page, "Retry")]] as const) {
    await become(page, {})
    await read(page, "wireguard.network.get", reply)
    await load(page, OFFICE, shown)
    await shot(`network-${state}`)
  }
  await open(page, "/wireguard/gone", {}, page.getByText("There is no network gone"))
  await shot("network-unknown")
  for (const network of PAGES) {
    await open(page, OFFICE, { network }, button(page, "Add host"))
    await shot(`network-${network}`)
  }
  await open(page, OFFICE, { network: "exceptions" }, button(page, "Add host"))
  await button(page, "Where hosts reach something else").focus()
  await expect(page.getByRole("tooltip")).toBeVisible()
  await shot("network-exceptions-open")
  await open(page, WORST, { network: "worst" }, button(page, "Add host"))
  await shot("network-worst")
})

inEveryView("every state of the hosts", async (page, here) => {
  const shot = (state: string) => shoot(page, here, state)
  await begin(page, here)
  const [worst] = fx.networks.allDown.members
  for (const [state, network, host] of [
    ["connected", "connected", "web-1"],
    ["through-the-network", "connected", "home-1"],
    ["down", "down", "home-1"],
    ["step", "firewallRefused", "web-2"],
    ["alone", "oneHost", "web-1"],
    ["worst", "allDown", worst!.host],
  ] as const) {
    await open(page, OFFICE, { network }, button(page, host))
    await button(page, host).click()
    await expect(dialog(page, `${host} in office`)).toBeVisible()
    await shot(`host-${state}`)
  }

  const add = dialog(page, "Add a host")
  for (const [state, hosts, shown] of [
    ["router", undefined, add.getByText("Works only if 51820/udp is passed on to this host.")],
    ["none", "none", add.getByText("No host can be added")],
    ["worst", "worst", add.getByRole("combobox", { name: "Host", exact: true })],
  ] as const) {
    await open(page, OFFICE, { hosts }, button(page, "Add host"))
    await button(page, "Add host").click()
    await expect(shown).toBeVisible()
    await shot(`add-host-${state}`)
  }
  await open(page, OFFICE, {}, button(page, "Add host"))
  await button(page, "Add host").click()
  await add.getByRole("combobox", { name: "Host", exact: true }).click()
  await expect(page.getByRole("option", { name: "web-4", exact: true })).toBeVisible()
  await shot("add-host-choices")
  await page.getByRole("option", { name: "home-4", exact: true }).click()
  await expect(add.getByText("Hosts that have none either cannot be connected to it: home-1, home-2.")).toBeVisible()
  await shot("add-host-nowhere")
  await pick(page, add, "Other hosts reach it at", "Another address")
  await button(add, "Review change").click()
  await expect(add.getByText("Enter an address other machines can use, such as 203.0.113.7.")).toBeVisible()
  await shot("add-host-error")
  await discardForm(page)
  await noDialog(page)
  await choose(page, "web-2", "Change address")
  await expect(dialog(page, "Address of web-2").getByRole("combobox")).toBeVisible()
  await shot("address")
  await page.keyboard.press("Escape")
  await noDialog(page)
  await choose(page, "office", "Settings")
  await expect(dialog(page, "Settings of office")).toBeVisible()
  await shot("settings")
})

inEveryView("every state of the devices", async (page, here) => {
  const shot = (state: string) => shoot(page, here, state)
  await begin(page, here)
  const form = dialog(page, "Add a device")
  for (const [state, network, path] of [["choices", "mixed", OFFICE], ["no-address", "noAddress", OFFICE], ["worst", "worst", WORST]] as const) {
    await open(page, path, { network }, button(page, "Add device"))
    await button(page, "Add device").click()
    if (state === "worst") for (const { host } of fx.networks.worst.members.slice(0, 8)) await box(form, host).click()
    await box(form, "The device made its own key").click()
    await shot(`add-device-${state}`)
  }

  const config = page.getByRole("dialog", { name: /^Configuration of / })
  for (const [state, network, noConfig, own] of [["one-host", "oneHost", false, false], ["own-key", "oneHost", false, true], ["missing", "oneHost", true, false], ["eight-hosts", "worst", false, false]] as const) {
    const eight = network === "worst"
    await open(page, eight ? WORST : OFFICE, { network, noConfig }, button(page, "Add device"))
    await button(page, "Add device").click()
    await form.getByLabel("Name", { exact: true }).fill("phone")
    if (eight) for (const { host } of fx.networks.worst.members.slice(0, 8)) await box(form, host).click()
    if (own) {
      await box(form, "The device made its own key").click()
      await form.getByLabel("Public key of the device").fill(fx.networks.connected.devices[0]!.publicKey)
    }
    await button(form, "Review change").click()
    await button(page.getByRole("dialog", { name: /^Add phone to / }), "Apply").click()
    await expect(config).toBeVisible()
    await shot(`config-${state}`)
    if (state === "one-host") {
      await button(config, "Close").click()
      await expect(page.getByRole("alertdialog")).toBeVisible()
      await shot("config-question")
    }
  }

  await open(page, OFFICE, { network: "deviceStates" }, button(page, "Actions for desktop"))
  await choose(page, "desktop", "What to change")
  await expect(dialog(page, "What to change on desktop")).toBeVisible()
  await shot("what-to-change")
  const [first] = fx.networks.worst.devices
  await open(page, WORST, { network: "worst" }, button(page, `Actions for ${first!.name}`))
  await choose(page, first!.name, "What to change")
  await expect(dialog(page, `What to change on ${first!.name}`)).toBeVisible()
  await shot("what-to-change-worst")
})

inEveryView("every state of the tab", async (page, here) => {
  const shot = (state: string) => shoot(page, here, `tab-${state}`)
  await begin(page, here)
  for (const [state, reply, shown] of [["loading", HANG, page.getByRole("status", { name: "Loading WireGuard" })], ["error", busy, button(page, "Retry")]] as const) {
    await become(page, {})
    await read(page, "wireguard.host.get", reply)
    await load(page, TAB, shown)
    await shot(state)
  }
  for (const [held, shown] of [
    ["default", heading(page, "Other interfaces")],
    ["unknown", heading(page, "Not part of a network here")],
    ["interfaces", heading(page, "Other interfaces")],
    ["empty", page.getByText("Not in a network")],
    ["offline", page.getByText("web-2 is offline. What else it holds cannot be read.")],
    ["refused", page.getByText(/^The firewall of web-3 refused a rule/)],
    ["worst", heading(page, "Other interfaces")],
  ] as const) {
    await open(page, TAB, { held }, shown)
    await shot(held)
  }
  await become(page, {}, false)
  await load(page, TAB, page.getByText("Off on this host"))
  await shot("off")
})
