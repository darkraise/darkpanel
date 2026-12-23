import { expect, test, type Page } from "@playwright/test"
import * as fx from "../src/modules/baseline-fixtures"
import type { Report, Row } from "../src/modules/baseline/types"
import { HOST_ID, mockApi } from "./fixtures"
import { axeScan, clipped, cutOff, escaping, overprinted, settle } from "./page-checks"

// The tab Security, its sheet and forms and the page Security as they stand in the
// shell on a phone, in both themes: nothing runs out of the page or its frame, with
// the longest names and lists as well, and WCAG 2.1 AA holds. The boards show the
// same parts at every width.
const PHONE = { width: 375, height: 812 }
const TAB = `/hosts/${HOST_ID}/baseline`
const url = (path: string) => `http://127.0.0.1:${process.env.E2E_PORT}${path}`
const json = (body: unknown) => ({ status: 200, contentType: "application/json", body: JSON.stringify(body) })

test.use({ timezoneId: "UTC", viewport: PHONE })
test.describe.configure({ timeout: 240_000 })

async function open(page: Page, path: string, { report = fx.reportDefault, hosts = fx.fleetDefault }: { report?: Report; hosts?: Row[] }) {
  await page.unrouteAll()
  await page.clock.setFixedTime(fx.baselineNow)
  await mockApi(page, { signedIn: true, baseline: true })
  await page.route(/\/actions\/baseline\.report\.get\/v1\/read$/, (r) => r.fulfill(json({ output: { ...report, hostId: HOST_ID } })))
  await page.route(/\/actions\/baseline\.report\.list\/v1\/read$/, (r) => r.fulfill(json({ output: { hosts } })))
  await page.goto(url(path))
}

// fits holds the settled view to its frame.
async function fits(page: Page, view: string) {
  await settle(page)
  expect.soft(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), `${view}: no sideways page scroll`).toBe(true)
  expect.soft(await escaping(page), `${view}: nothing runs past the page outside a scroll box`).toEqual([])
  expect.soft(await cutOff(page), `${view}: no table is wider than its frame`).toEqual([])
  expect.soft(await clipped(page), `${view}: text stays inside its cell`).toEqual([])
  expect.soft(await overprinted(page), `${view}: no text runs over the next table cell`).toEqual([])
}

async function audit(page: Page, view: string) {
  await fits(page, view)
  expect.soft(await axeScan(page), `${view}: axe finds no WCAG 2.1 AA violation`).toEqual([])
}

const worst = fx.reportWorst.checks.find((c) => c.id === "accounts.empty-password")!.findings[0]!
// A plan with the longest value and reason, and no point in them to break a line at.
const worstPlan = {
  ...fx.acceptPlan,
  expiresAt: "2099-01-01T00:00:00Z",
  diff: [
    { op: "+", text: `Accept "${worst.title}" on web-1 (critical)` },
    { op: " ", text: `value: ${"account-".repeat(37)}` },
    { op: " ", text: "without an end date" },
    { op: " ", text: "ends earlier when this changes or becomes more severe" },
    { op: " ", text: `reason: ${"supplier".repeat(62)}` },
  ],
}

for (const theme of ["light", "dark"] as const) {
  test.describe(theme, () => {
    test.beforeEach(async ({ page }) => {
      await page.addInitScript((mode) => localStorage.setItem("mode", mode), theme)
    })

    test(`the tab on a phone, ${theme}`, async ({ page }) => {
      const findings = page.getByRole("table", { name: "Open findings" })
      await open(page, TAB, {})
      await expect(findings).toBeVisible()
      await expect(page.locator("html")).toHaveAttribute("data-mode", theme)
      await audit(page, "the tab")
      await page.getByRole("tab", { name: "Not applicable (3)" }).click()
      await expect(page.getByRole("table", { name: "Checks" })).toBeVisible()
      await expect(page.getByRole("tab", { name: "Not applicable (3)" })).toBeInViewport({ ratio: 1 })
      await audit(page, "the checks that do not apply")

      await open(page, TAB, { report: fx.reportOffline })
      await expect(page.getByRole("note")).toBeVisible()
      await audit(page, "a check that failed")
      await open(page, TAB, { report: fx.reportUnknown })
      await expect(page.getByRole("button", { name: "Show them" })).toBeVisible()
      await audit(page, "nothing open")

      await open(page, TAB, { report: fx.reportWorst })
      await expect(findings.getByRole("row").last()).toBeAttached()
      await fits(page, "the tab at its worst")
      await page.getByRole("tab", { name: /^Accepted/ }).click()
      await expect(page.getByRole("table", { name: "Accepted findings" })).toBeVisible()
      await fits(page, "the accepted findings at their worst")
    })

    test(`the sheet and the forms on a phone, ${theme}`, async ({ page }) => {
      await open(page, TAB, {})
      const forged = "eth0 accepts forged sender addresses"
      await page.getByRole("button", { name: forged }).click()
      await expect(page.getByRole("dialog", { name: forged }).getByRole("button", { name: /^Copy/ })).toBeVisible()
      await audit(page, "a finding with a command")

      await open(page, TAB, { report: fx.reportWorst })
      await page.route(/\/actions\/baseline\.finding\.accept\/v1\/plan$/, (r) => r.fulfill(json(worstPlan)))
      await page.getByRole("button", { name: worst.title }).first().click()
      const sheet = page.getByRole("dialog", { name: worst.title })
      await expect(sheet.getByRole("button", { name: "Accept…" })).toBeVisible()
      await audit(page, "a finding at its worst")

      await sheet.getByRole("button", { name: "Accept…" }).click()
      const form = page.getByRole("dialog", { name: "Accept this finding" })
      await form.getByLabel("Ends on").fill("2026-12-01")
      await form.getByRole("button", { name: "Review change" }).click()
      await expect(form.getByText("Say why this is fine here")).toBeVisible()
      await audit(page, "the form with errors")
      await form.getByLabel("Reason").fill("supplier".repeat(62))
      await form.getByLabel("Ends on").fill("")
      await form.getByRole("button", { name: "Review change" }).click()
      await expect(page.getByLabel("Planned changes")).toBeVisible()
      await audit(page, "the review")
    })

    test(`the page Security on a phone, ${theme}`, async ({ page }) => {
      const hosts = page.getByRole("table", { name: "Hosts" })
      await open(page, "/security", { hosts: [...fx.fleetDefault, ...fx.fleetUnchecked] })
      await expect(hosts).toBeVisible()
      await audit(page, "the hosts")
      await page.getByRole("textbox", { name: "Filter hosts" }).fill("mars")
      await expect(page.getByRole("button", { name: "Clear filter" })).toBeVisible()
      await audit(page, "no host matches")
      await open(page, "/security", { hosts: fx.fleetWorst })
      await expect(hosts.getByRole("row").last()).toBeAttached()
      await fits(page, "200 hosts")
    })
  })
}
