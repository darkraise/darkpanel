import { mkdirSync } from "node:fs"
import { expect, test, type Page } from "@playwright/test"
import type { FiredAlert, Host } from "../src/api/types"
import * as fx from "../src/modules/monitors/fixtures"
import type { MonitorList, Range } from "../src/modules/monitors/types"
import { mockApi } from "./fixtures"
import { axeScan, clipped, cutOff, escaping, overprinted, settle, squeezed } from "./page-checks"

// The monitors, their forms and the Alerts page in every state, at every viewport
// and theme of the UI profile. Each state is audited for sideways scroll, cut text
// and WCAG 2.1 AA, and saved as <screen>-<state>-<width>-<theme>.png to SHOTS_DIR,
// or to the Playwright results.
const VIEWPORTS = [{ width: 375, height: 812 }, { width: 768, height: 1024 }, { width: 1440, height: 900 }] as const
const THEMES = ["light", "dark"] as const
interface Here {
  vp: { width: number; height: number }
  theme: (typeof THEMES)[number]
}
const OUT = process.env.SHOTS_DIR ?? "node_modules/.playwright-results/monitors"
// A read that fails is tried twice more before its page says so.
const RETRIED = { timeout: 20_000 }
const url = (path: string) => `http://127.0.0.1:${process.env.E2E_PORT}${path}`

test.describe.configure({ timeout: 240_000 })
test.use({ timezoneId: "UTC" })
test.beforeAll(() => void mkdirSync(OUT, { recursive: true }))

const json = (body: unknown, status = 200) => ({ status, contentType: "application/json", body: JSON.stringify(body) })
const problem = (status: number, code: string, detail: string, errors: { path: string; message: string }[] = []) =>
  json({ type: "about:blank", title: "Refused", status, detail, code, errors }, status)
const busy = problem(503, "unavailable", "The controller is busy; try again")

type Input = Record<string, unknown>
type Answer = "hang" | ReturnType<typeof json> | ((input: Input) => unknown)
const ok = (output: unknown): Answer => json({ output })

// answer answers one action from now on.
async function answer(page: Page, name: string, to: Answer, op = "read") {
  const route = new RegExp(`/actions/${name.replace(/\./g, "\\.")}/v1/${op}$`)
  await page.unroute(route)
  await page.route(route, (r) => {
    if (to === "hang") return undefined
    if (typeof to !== "function") return r.fulfill(to)
    return r.fulfill(json({ output: to((r.request().postDataJSON() as { input: Input }).input) }))
  })
}

type Who = "admin" | "operate" | "read"

async function boot(page: Page, { vp, theme }: Here, { who = "admin", hosts = who === "admin" ? fx.formHosts : fx.memberHosts(who) }: { who?: Who; hosts?: Host[] } = {}) {
  await page.setViewportSize(vp)
  await page.clock.setFixedTime(fx.monitorsNow)
  await page.addInitScript((mode) => localStorage.setItem("mode", mode), theme)
  await mockApi(page, { signedIn: true, m12: who === "admin" ? undefined : who })
  await page.route(/\/api\/v1\/events$/, (route) => route.fulfill({ status: 200, contentType: "text/event-stream", body: "retry: 200\n\n" }))
  await answer(page, "core.host.list", ok({ hosts }))
  await answer(page, "notify.channel.list", ok({ channels: [] }))
}

// snap audits and saves the settled view. The shell scrolls inside its own
// container, so a page without a dialog is shot in a window as tall as its content,
// at most 5000 px.
async function snap(page: Page, { vp, theme }: Here, screen: string, state: string) {
  const name = `${screen}-${state}-${vp.width}-${theme}`
  await settle(page)
  expect.soft(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), `${name}: no sideways page scroll`).toBe(true)
  expect.soft(await escaping(page), `${name}: nothing runs past the viewport outside a scroll box`).toEqual([])
  expect.soft(await cutOff(page), `${name}: no table is wider than its frame`).toEqual([])
  expect.soft(await clipped(page), `${name}: text stays inside its cell`).toEqual([])
  expect.soft(await overprinted(page), `${name}: no text runs over the next table cell`).toEqual([])
  expect.soft(await squeezed(page), `${name}: no table column is squeezed below 12 characters a line`).toEqual([])
  expect.soft(await axeScan(page), `${name}: axe finds no WCAG 2.1 AA violation`).toEqual([])
  const need =
    (await page.locator("[role=dialog], [role=menu]").count()) > 0
      ? 0
      : await page.evaluate(() => {
          let el = document.querySelector("main")
          while (el !== null && !/auto|scroll/.test(getComputedStyle(el).overflowY)) el = el.parentElement
          return el === null ? 0 : el.scrollHeight + (window.innerHeight - el.clientHeight)
        })
  const grown = need > vp.height
  if (grown) {
    await page.setViewportSize({ width: vp.width, height: Math.min(need, 5000) })
    await settle(page)
  }
  await page.screenshot({ path: `${OUT}/${name}.png` })
  if (grown) await page.setViewportSize(vp)
}

// A dialog taller than the window is shot whole in a tall one.
async function tall(page: Page, here: Here, screen: string, state: string) {
  const vp = { width: here.vp.width, height: 2000 }
  await page.setViewportSize(vp)
  await snap(page, { ...here, vp }, screen, state)
  await page.setViewportSize(here.vp)
}

interface ListState {
  list: MonitorList | "hang" | "error"
  text: string | RegExp
  search?: string
}

const LISTS: Record<string, ListState> = {
  loading: { list: "hang", text: "Websites, services and certificates, checked from your hosts." },
  error: { list: "error", text: "Couldn't load the monitors: The controller is busy; try again" },
  empty: { list: fx.lists.empty, text: "No monitors yet" },
  default: { list: fx.lists.default, text: "Failed 1 of 3 checks: no answer within 10 s" },
  problems: { list: fx.lists.problems, text: "and 3 more hosts" },
  "not-running": { list: fx.lists.notRunning, text: "Checks are not running. Nothing is measured until they start again." },
  "no-channel": { list: fx.lists.noChannel, text: /No channel takes the alerts of 3 monitors/ },
  "critical-only": { list: fx.lists.criticalOnly, text: /No channel takes the certificate warnings of 2 monitors/ },
  "of-a-host": { list: fx.lists.default, text: /^Pause these/, search: "?host=h-web-1" },
  "no-match": { list: fx.lists.default, text: "No monitor matches", search: "?q=zzz" },
  worst: { list: fx.lists.worst, text: /^Showing 100 of 500/ },
}

const RULES: FiredAlert[] = Array.from({ length: 50 }, (_, i) => ({
  ruleId: "r1", ruleName: "Disk almost full", metric: "disk", severity: i % 4 === 0 ? "critical" : "warning", hostId: `h-${i}`, hostName: `web-${String(i).padStart(3, "0")}`, subject: `/srv/data-${i}`,
  state: "firing", since: "2026-12-22T14:05:00Z", value: 90 + (i % 9),
}))

const answerOf = (value: unknown): Answer => (value === "hang" ? "hang" : value === "error" ? busy : ok(value))

for (const theme of THEMES) {
  for (const vp of VIEWPORTS) {
    const here = { vp, theme }

    test(`monitors ${vp.width} ${theme}`, async ({ page }) => {
      await boot(page, here)
      for (const [state, { list, text, search = "" }] of Object.entries(LISTS)) {
        await answer(page, "monitors.monitor.list", answerOf(list))
        await page.goto(url(`/monitors${search}`))
        await expect(page.getByText(text).first()).toBeVisible(RETRIED)
        await snap(page, here, "list", state)
      }
      await answer(page, "monitors.monitor.list", ok(fx.lists.default))
      await page.goto(url("/monitors"))
      const menu = page.getByRole("button", { name: "Actions for shop" })
      await expect(menu).toBeVisible()
      const first = page.getByRole("button", { name: /^Actions for/ }).first() // in sight without scrolling down
      if (vp.width === 1440) await expect(first, "the row menu needs no sideways scroll").toBeInViewport({ ratio: 1 })
      // A change reads the list again, and this time it fails.
      await answer(page, "monitors.monitor.list", busy)
      await answer(page, "monitors.monitor.check", ok({ results: [fx.checks.passed] }))
      await menu.click()
      await snap(page, here, "list", "menu")
      await page.getByRole("menuitem", { name: "Check now" }).click()
      await expect(page.getByText("shop passed: 200 in 120 ms")).toBeVisible()
      await expect(page.getByText("Couldn't load the monitors: The controller is busy; try again")).toBeVisible(RETRIED)
      await expect(menu).toBeVisible()
      await snap(page, here, "list", "stale")
    })

    test(`monitors for members ${vp.width} ${theme}`, async ({ page, context }) => {
      for (const [state, who, list, text, hosts] of [
        ["operator", "operate", fx.lists.operator, "Failed 1 of 3 checks: no answer within 10 s", undefined],
        ["viewer", "read", fx.lists.viewer, "Failed 1 of 3 checks: no answer within 10 s", undefined],
        ["empty-member", "read", fx.lists.emptyMember, "No monitors on your hosts", undefined],
        ["no-hosts", "read", fx.lists.emptyMember, "No hosts yet", []],
      ] as const) {
        const own = state === "operator" ? page : await context.newPage()
        await boot(own, here, { who, hosts: hosts === undefined ? undefined : [...hosts] })
        await answer(own, "monitors.monitor.list", ok(list))
        await own.goto(url("/monitors"))
        await expect(own.getByText(text).first()).toBeVisible()
        await snap(own, here, "list", state)
        if (state === "no-hosts") {
          await own.goto(url("/alerts"))
          await expect(own.getByText(text).first()).toBeVisible()
          await snap(own, here, "alerts", state)
        }
        if (own !== page) await own.close()
      }
    })

    test(`one monitor ${vp.width} ${theme}`, async ({ page, context }) => {
      const visit = async (own: Page, name: keyof typeof fx.pages, details: Answer, text: string | RegExp) => {
        const { events, details: shown } = fx.pages[name]
        await answer(own, "monitors.monitor.get", details)
        await answer(own, "monitors.monitor.events", ok(events))
        await answer(own, "monitors.monitor.history", ({ range }) => fx.historyOf(range as Range, shown.monitor))
        await own.goto(url(`/monitors/${shown.monitor.id}`))
        await expect(own.getByText(text).first()).toBeVisible(RETRIED)
      }
      const open = async (own: Page, state: string, ...what: [name: keyof typeof fx.pages, details: Answer, text: string | RegExp]) => {
        await visit(own, ...what)
        await snap(own, here, "monitor", state)
      }
      await boot(page, here)
      await open(page, "loading", "up", "hang", "All monitors")
      await open(page, "error", "up", busy, "Couldn't load the monitor: The controller is busy; try again")
      await open(page, "unknown", "up", problem(404, "not_found", "there is no such monitor"), "No such monitor")
      for (const name of Object.keys(fx.pages) as (keyof typeof fx.pages)[]) {
        const member = name === "operator" ? "operate" : name === "viewer" ? "read" : null
        const own = member === null ? page : await context.newPage()
        if (member !== null) await boot(own, here, { who: member })
        // The line below the chart comes with the last of the reads.
        await open(own, name, name, ok(fx.pages[name].details), /in the last 24 hours\.$/)
        if (own !== page) await own.close()
      }
      await visit(page, "up", ok(fx.pages.up.details), /in the last 24 hours\.$/)
      // A check reads the page again, and this time it fails.
      await answer(page, "monitors.monitor.get", busy)
      await answer(page, "monitors.monitor.check", ok({ results: [fx.checks.passed] }))
      await page.getByRole("button", { name: "Check now" }).click()
      await expect(page.getByText("Couldn't load the monitor: The controller is busy; try again")).toBeVisible(RETRIED)
      await expect(page.getByRole("region", { name: "Uptime" })).toBeVisible()
      await snap(page, here, "monitor", "stale")
    })

    test(`monitor forms ${vp.width} ${theme}`, async ({ page }) => {
      const form = page.getByRole("dialog")
      const pick = async (label: string, option: string) => {
        await form.getByRole("combobox", { name: label }).click()
        await page.getByRole("option", { name: option, exact: true }).click()
      }
      const add = async () => {
        await page.goto(url("/monitors"))
        await page.getByRole("button", { name: "Add monitor" }).click()
        await expect(form.getByRole("textbox", { name: "Address" })).toBeVisible()
      }
      const shoot = (state: string) => tall(page, here, "form", state)
      const typeShop = () => form.getByRole("textbox", { name: "Address" }).fill("https://shop.example.com/health?token=8c1f0a")
      await boot(page, here)
      await answer(page, "monitors.monitor.list", ok(fx.lists.default))

      await add()
      await snap(page, here, "form", "window")
      await shoot("website-empty")
      await typeShop()
      await shoot("website")
      for (const [option, state] of [["TCP port", "port"], ["Certificate", "certificate"], ["Ping", "ping"]] as const) {
        await pick("What to check", option)
        await shoot(state)
      }

      await add()
      await form.getByRole("button", { name: "Review change" }).click()
      await expect(form.getByText("Enter the address")).toBeVisible()
      await shoot("errors")
      await typeShop()
      await answer(page, "monitors.monitor.create", problem(422, "request.invalid_input", "the input is invalid", [
        { path: "/target", message: "no monitor may check 169.254.169.254: link-local, multicast and cloud metadata addresses are refused" },
        { path: "/name", message: "another monitor has this name" }, { path: "/timeoutSeconds", message: "1 to 30, and shorter than the interval" },
      ]), "plan")
      await form.getByRole("button", { name: "Review change" }).click()
      await expect(form.getByRole("textbox", { name: "Timeout" })).toBeVisible()
      await shoot("refused")
      await answer(page, "monitors.monitor.create", problem(409, "monitors.limit", "control-1 checks 200 monitors already, the most for one host; choose another host to check from"), "plan")
      await form.getByRole("button", { name: "Review change" }).click()
      await expect(form.getByRole("alert")).toBeVisible()
      await shoot("limit")

      await add()
      await typeShop()
      for (const [state, to, text] of [
        ["test-running", "hang", "Testing from control-1…"],
        ["test-passed", ok(fx.tests.passed), "Passed: 200 in 120 ms. The certificate ends on Mar 14, 2027."],
        ["test-failed", ok(fx.tests.failed), "Failed: the server answered 503."],
        ["test-not-run", ok(fx.tests.notRun), "The test could not run: web-1 is offline."],
      ] as const) {
        await answer(page, "monitors.monitor.test", to)
        // Another text to look for makes it another test.
        await form.getByRole("textbox", { name: "Text in the answer (optional)" }).fill(state)
        await form.getByRole("button", { name: "Test" }).click()
        await expect(form.getByRole("status")).toHaveText(text)
        await shoot(state)
      }
      await form.getByRole("button", { name: "Timing" }).click()
      await expect(form.getByRole("textbox", { name: "Interval" })).toBeVisible()
      await shoot("timing")
      await pick("Belongs to", "control-1")
      await expect(form.getByText("When control-1 is down, this monitor is silent. Another host can check it.")).toBeVisible()
      await shoot("same-host")
      await form.getByRole("combobox", { name: "Checked from" }).click()
      await expect(page.getByRole("option", { name: "off-1: the monitors module is off" })).toBeVisible()
      await shoot("hosts")

      await answer(page, "core.host.list", ok({ hosts: fx.manyHosts }))
      await add()
      for (const [label, state] of [["Belongs to", "many-hosts"], ["Checked from", "many-places"]] as const) {
        await form.getByRole("combobox", { name: label }).click()
        await expect(page.getByRole("option", { name: /^host-498-/ })).toBeAttached()
        await snap(page, here, "form", state)
        await page.keyboard.press("Escape")
      }
      await pick("Belongs to", fx.manyHosts[2]!.name)
      await pick("Checked from", fx.manyHosts[2]!.name)
      await shoot("many-hosts-chosen")

      const { details } = fx.pages.worst
      const { hostId, hostName, placeId, placeName } = details.monitor
      const longest = [{ id: hostId, name: hostName }, { id: placeId, name: placeName }].map((h): Host => ({ ...fx.formHosts[0]!, isLocal: false, ...h }))
      await answer(page, "core.host.list", ok({ hosts: [...fx.formHosts, ...longest] }))
      await answer(page, "monitors.monitor.list", ok({ ...fx.lists.empty, monitors: [details.monitor] }))
      const edit = async () => {
        await page.goto(url("/monitors"))
        await page.getByRole("button", { name: /^Actions for/ }).click()
        await page.getByRole("menuitem", { name: "Edit" }).click()
      }
      await answer(page, "monitors.monitor.get", "hang")
      await edit()
      await expect(form.getByLabel("Loading the monitor")).toBeVisible()
      await snap(page, here, "form", "loading")
      await answer(page, "monitors.monitor.get", ok(details))
      await edit()
      await expect(form.getByRole("textbox", { name: "Address" })).toBeVisible()
      await form.getByRole("button", { name: "Timing" }).click()
      await shoot("edit-worst")

      await answer(page, "core.host.list", ok({ hosts: fx.noPlaces }))
      await add()
      await expect(form.getByText("No host can check now")).toBeVisible()
      await shoot("no-host")
    })

    test(`suggestions and pauses ${vp.width} ${theme}`, async ({ page }) => {
      const dialog = page.getByRole("dialog")
      const shoot = (state: string) => snap(page, here, "suggest", state)
      const open = async (known: Answer, list: MonitorList = fx.lists.default) => {
        await answer(page, "monitors.monitor.list", ok(list))
        await answer(page, "monitors.suggestion.list", known)
        await page.goto(url("/monitors"))
        await page.getByRole("button", { name: "Suggest monitors" }).click()
      }
      await boot(page, here)
      await open("hang")
      await expect(dialog.getByText("Asking your hosts…")).toBeVisible()
      await shoot("asking")
      await open(busy)
      await expect(dialog.getByText("Couldn't load the suggestions: The controller is busy; try again")).toBeVisible(RETRIED)
      await shoot("error")
      await open(ok(fx.suggestions.none))
      await expect(dialog.getByText("Nothing new to suggest")).toBeVisible()
      await shoot("none")
      await open(ok(fx.suggestions.default))
      await expect(dialog.getByRole("checkbox", { name: "git.example.com" })).toBeVisible()
      await shoot("default")
      await dialog.getByRole("button", { name: "Add monitors" }).click()
      await expect(dialog.getByRole("alert")).toBeVisible()
      await shoot("nothing-ticked")
      await answer(page, "monitors.monitor.test", ({ checks }) => fx.testsOf((checks as { id: string }[]).map((c) => c.id)))
      await dialog.getByRole("button", { name: "Select all" }).click()
      await dialog.getByRole("button", { name: "Test selected" }).click()
      await expect(dialog.getByRole("status")).toHaveText("3 of 5 passed.")
      await shoot("tested")
      await open(ok(fx.suggestions.notes))
      await expect(dialog.getByRole("list", { name: "Left out" })).toBeAttached()
      await shoot("notes")
      await open(ok(fx.suggestions.worst), fx.lists.crowded)
      await dialog.getByRole("button", { name: "Select all" }).click()
      await expect(dialog.getByText("control-1 has room for 12 more")).toBeVisible()
      await shoot("no-room")
      await open(ok(fx.suggestions.worst))
      await dialog.getByRole("button", { name: "Select all" }).click()
      await dialog.getByRole("button", { name: "Test selected" }).click()
      await expect(dialog.getByRole("status")).toHaveText("67 of 100 passed.")
      await shoot("worst")
      await dialog.getByRole("list", { name: "Left out" }).scrollIntoViewIfNeeded()
      await shoot("worst-end")

      await answer(page, "monitors.monitor.list", ok(fx.lists.default))
      await page.goto(url("/monitors"))
      await page.getByRole("button", { name: "Actions for shop" }).click()
      await page.getByRole("menuitem", { name: "Pause" }).click()
      await expect(dialog.getByRole("radio", { name: "7 days" })).toBeVisible()
      await snap(page, here, "pause", "one")
      await page.goto(url("/monitors?host=h-web-1"))
      await page.getByRole("button", { name: /^Pause these/ }).click()
      await expect(dialog.getByRole("radio", { name: "7 days" })).toBeVisible()
      await snap(page, here, "pause", "several")
    })

    test(`alerts ${vp.width} ${theme}`, async ({ page }) => {
      await boot(page, here)
      for (const [state, rules, monitors, text] of [
        ["loading", "hang", "hang", "Firing alerts, and the rules that raise them."],
        ["none", { alerts: [] }, fx.alerts.none, "No alerts are firing."],
        ["default", { alerts: RULES.slice(0, 3) }, fx.alerts.default, "wiki is down"],
        ["rules-failed", "error", fx.alerts.default, "Couldn't load alerts: The controller is busy; try again"],
        ["monitors-failed", { alerts: RULES.slice(0, 3) }, "error", "Couldn't load the alerts of monitors: The controller is busy; try again"],
        ["worst", { alerts: RULES }, fx.alerts.worst, "Disk almost full on /srv/data-49"],
      ] as const) {
        await answer(page, "metrics.alert.list-rules", ok({ rules: [] }))
        await answer(page, "metrics.alert.list", answerOf(rules))
        await answer(page, "monitors.alert.list", answerOf(monitors))
        await page.goto(url("/alerts"))
        await expect(page.getByText(text).first()).toBeVisible(RETRIED)
        await snap(page, here, "alerts", state)
      }
    })
  }

  // The narrowest window in which the lists are tables and not cards.
  test(`the tables just before they become cards ${theme}`, async ({ page }) => {
    const here = { vp: { width: 1100, height: 900 }, theme }
    await boot(page, here)
    await answer(page, "metrics.alert.list", ok({ alerts: RULES.slice(0, 3) }))
    await answer(page, "metrics.alert.list-rules", ok({ rules: [] }))
    await answer(page, "monitors.alert.list", ok(fx.alerts.default))
    await page.goto(url("/monitors"))
    await expect(page.getByRole("button", { name: "Actions for shop" })).toBeVisible()
    await snap(page, here, "list", "default")
    await page.goto(url("/alerts"))
    await expect(page.getByText("wiki is down")).toBeVisible()
    await snap(page, here, "alerts", "default")
  })
}
