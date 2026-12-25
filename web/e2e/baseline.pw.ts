import { expect as defaultExpect, test, type Locator, type Page } from "@playwright/test"
import type { Host } from "../src/api/types"
import * as fx from "../src/modules/baseline-fixtures"
import type { Acceptance, Check, Finding, Report, Row } from "../src/modules/baseline/types"
import { HOST_ID, mockApi } from "./fixtures"

// The security check in a browser: the tab Security of a host, its sheet and
// forms, and the page Security. The clock stands at the time of the fixtures.
test.use({ timezoneId: "UTC", locale: "en-US", viewport: { width: 1440, height: 900 } })
test.describe.configure({ timeout: 120_000 })
// The page asks for the report every 2 seconds while a check runs, and asks
// again twice when a read fails.
const expect = defaultExpect.configure({ timeout: 15_000 })

const url = (path: string) => `http://127.0.0.1:${process.env.E2E_PORT}${path}`
const TAB = `/hosts/${HOST_ID}/baseline`
const SIGN_IN = "2 accounts can sign in over SSH with a password"
const FORGED = "eth0 accepts forged sender addresses"
const PROGRAM = "deploy can change a program that backup.service starts"
const REDIS = "Redis (6379/tcp) is open to everybody"

const json = (body: unknown, status = 200) => ({ status, contentType: "application/json", body: JSON.stringify(body) })
const refusal = (code: string, detail: string, status = 409) => json({ type: "about:blank", title: detail, status, detail, code }, status)
const busy = refusal("unavailable", "The controller is busy; try again", 503)

type Answer = ReturnType<typeof json>
type Input = Record<string, unknown>

// Controller is what the reads and actions of the security check answer from now
// on; a test changes it as a check or another admin would.
interface Controller {
  report: Report | "hang" | "error"
  hosts: Row[] | "hang" | "error"
  onCheck: () => Answer
  onPlan: (action: string, input: Input) => Answer
  onApply: (action: string, input: Input) => void
  // The inputs of the plans and of the checks that were asked for, by action.
  sent: { action: string; input: Input }[]
}

interface Opening {
  scope?: true | "operate" | "read"
  report?: Controller["report"]
  hosts?: Controller["hosts"]
  path?: string
  m11?: boolean
  editHost?: (h: Host) => Host
}

const planOf = (action: string) => json({ ...(action.endsWith("reopen") ? fx.withdrawPlan : fx.acceptPlan), planId: `plan-${action}`, expiresAt: "2099-01-01T00:00:00Z" })
const changeOf = (action: string) => ({
  id: `change-${action}`, hostId: null, action, version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: fx.baselineNow, updatedAt: fx.baselineNow,
  revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null,
})

async function open(page: Page, { scope = true, report = fx.reportDefault, hosts = fx.fleetDefault, path = TAB, m11, editHost }: Opening = {}): Promise<Controller> {
  const controller: Controller = { report, hosts, onCheck: () => json({ output: { state: "started" } }), onPlan: planOf, onApply: () => undefined, sent: [] }
  const planned = new Map<string, Input>()
  await page.clock.setFixedTime(fx.baselineNow)
  await mockApi(page, { signedIn: true, baseline: scope, m11, editHost })
  await page.route(/\/actions\/baseline\.report\.get\/v1\/read$/, (r) => {
    const now = controller.report
    return now === "hang" ? undefined : r.fulfill(now === "error" ? busy : json({ output: { ...now, hostId: HOST_ID } }))
  })
  await page.route(/\/actions\/baseline\.report\.list\/v1\/read$/, (r) => {
    controller.sent.push({ action: "baseline.report.list", input: {} })
    const now = controller.hosts
    return now === "hang" ? undefined : r.fulfill(now === "error" ? busy : json({ output: { hosts: now } }))
  })
  await page.route(/\/actions\/baseline\.report\.check\/v1\/read$/, (r) => {
    controller.sent.push({ action: "baseline.report.check", input: (r.request().postDataJSON() as { input: Input }).input })
    return r.fulfill(controller.onCheck())
  })
  await page.route(/\/actions\/baseline\.finding\.[a-z]+\/v1\/(plan|apply)$/, (r) => {
    const [, action = "", step] = /actions\/([^/]+)\/v1\/(plan|apply)$/.exec(r.request().url())!
    if (step === "plan") {
      const { input } = r.request().postDataJSON() as { input: Input }
      controller.sent.push({ action, input })
      planned.set(action, input)
      return r.fulfill(controller.onPlan(action, input))
    }
    controller.onApply(action, planned.get(action) ?? {})
    return r.fulfill(json(changeOf(action), 202))
  })
  await page.route(/\/api\/v1\/changes\/change-baseline\.[^/]+$/, (r) => r.fulfill(json(changeOf(/change-([^/]+)$/.exec(r.request().url())![1]!))))
  await page.goto(url(path))
  return controller
}

// edited is report with one check as over says, and with counts that fit.
function edited(report: Report, id: string, over: (check: Check) => Partial<Check>, counts: Partial<Report["counts"]>): Report {
  return { ...report, counts: { ...report.counts, ...counts }, checks: report.checks.map((c) => (c.id === id ? { ...c, ...over(c) } : c)) }
}

const accepted = (over: Partial<Acceptance>): Acceptance => ({ reason: "Office only", value: "anna, deploy", until: "", by: "admin", at: fx.baselineNow, ended: "", endedAt: "", ...over })
const decided = (acceptance: Acceptance | null) => (c: Check) => ({ findings: c.findings.map((f): Finding => ({ ...f, acceptance })) })
// The default report with SIGN_IN accepted: one high finding less is open.
const signInAccepted = edited(fx.reportDefault, "ssh.password", decided(accepted({})), { high: 2, accepted: 3 })

const results = (page: Page) => page.getByRole("tablist", { name: "Results" })
const tab = (page: Page, name: string | RegExp) => results(page).getByRole("tab", { name })
const row = (page: Page, title: string) => page.getByRole("main").getByRole("button", { name: title, exact: true })
const sheetOf = (page: Page, title: string) => page.getByRole("dialog", { name: title, exact: true })
const toastTitle = (page: Page, text: string) => page.locator(".dr-toast-title", { hasText: text })
const toastText = (page: Page, text: string) => page.locator(".dr-toast-description").and(page.getByText(text, { exact: true }))
// The line with the name of the section, its pill and Check now.
const header = (page: Page) => page.getByRole("heading", { level: 2, name: "Security check" }).locator("..")
const hostRow = (page: Page, name: string) => page.getByRole("table", { name: "Hosts" }).getByRole("row").filter({ has: page.getByRole("link", { name, exact: true }) })
const hostNames = (page: Page) => page.getByRole("table", { name: "Hosts" }).locator("tbody tr td:first-child")

// tabTo presses Tab until target has the focus, as somebody without a mouse
// reaches it.
async function tabTo(page: Page, target: Locator) {
  await expect(target).toBeVisible()
  for (let i = 0; i < 90; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return
    await page.keyboard.press("Tab")
  }
  await expect(target).toBeFocused()
}

async function press(page: Page, target: Locator) {
  await expect(target).toBeEnabled()
  await tabTo(page, target)
  await page.keyboard.press("Enter")
}

test("report: counts, tabs and rows for every outcome, and how many more there are of a kind", async ({ page }) => {
  const controller = await open(page)
  const main = page.getByRole("main")
  for (const name of ["Critical: 1", "High: 3", "Medium: 4", "Low: 2"]) await expect(main.getByRole("group", { name, exact: true })).toBeVisible()
  await expect(results(page).getByRole("tab")).toHaveText(["Open (10)", "Accepted (2)", "Unknown (1)", "Passed (27)", "Not applicable (3)"])
  await expect(header(page).locator("[data-status]")).toHaveText("1 critical")

  const findings = page.getByRole("table", { name: "Open findings" })
  await expect(findings.getByRole("row")).toHaveCount(11)
  await expect(findings.getByRole("row").nth(1)).toHaveText(/^Redis \(6379\/tcp\) is open to everybody\s*Critical\s*Firewall and ports\s*Dec 20$/)
  await expect(main.getByText("1 check could not be made")).toBeVisible()
  await expect(main).not.toContainText("%")

  for (const [name, table, rows, first] of [
    [/^Accepted/, "Accepted findings", 2, /^Container traefik can control Docker\s*Jan 31, 2027\s*mia$/],
    [/^Unknown/, "Checks", 1, /^Programs that start as root\s*Files and services$/],
    [/^Passed/, "Checks", 27, /^Root sign-in with a password\s*SSH$/],
    [/^Not applicable/, "Checks", 3, /Firewall and ports$/],
  ] as const) {
    await tab(page, name).click()
    const list = page.getByRole("table", { name: table })
    await expect(list.getByRole("row")).toHaveCount(rows + 1)
    await expect(list.getByRole("row").nth(1)).toHaveText(first)
    await expect(main).not.toContainText("%")
  }

  controller.report = fx.reportMany
  await page.goto(url(TAB))
  await expect(tab(page, "Open (62)")).toBeVisible()
  await expect(main.getByRole("group", { name: "High: 62", exact: true })).toBeVisible()
  const more = findings.getByRole("row").last()
  await expect(more).toHaveText("and 12 more of this kind")
  await expect(more.getByRole("button")).toHaveCount(0)
  await expect(findings.getByRole("row")).toHaveCount(52)
})

test("keyboard: read a finding, copy its command, accept it and withdraw that", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"])
  const controller = await open(page)
  const forged = fx.reportDefault.checks.find((c) => c.id === "net.rp-filter")!.findings[0]!
  controller.onApply = (action, { reason, until }) => {
    const acceptance = action === "baseline.finding.accept" ? accepted({ reason: String(reason), until: String(until), value: "0" }) : null
    controller.report = acceptance === null ? fx.reportDefault : edited(fx.reportDefault, "net.rp-filter", decided(acceptance), { low: 1, accepted: 3 })
  }

  await tabTo(page, row(page, FORGED))
  await page.keyboard.press("Enter")
  const sheet = sheetOf(page, FORGED)
  await expect(sheet.getByRole("heading", { level: 2, name: FORGED })).toBeFocused()
  await press(page, sheet.getByRole("button", { name: "Copy: Turn the check on" }))
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(forged.remedy.commands[0]!.text)
  await page.keyboard.press("Escape")
  await expect(sheet).toBeHidden()
  await expect(row(page, FORGED), "the row has the focus again").toBeFocused()

  await page.keyboard.press("Enter")
  await press(page, sheet.getByRole("button", { name: "Accept…" }))
  const form = page.getByRole("dialog", { name: "Accept this finding" })
  await tabTo(page, form.getByLabel("Reason"))
  await page.keyboard.type("The provider drops them")
  await tabTo(page, form.getByLabel("Ends on"))
  await page.keyboard.type("01312027")
  await expect(form.getByLabel("Ends on")).toHaveValue("2027-01-31")
  await press(page, form.getByRole("button", { name: "Review change" }))
  await press(page, page.getByRole("button", { name: "Apply", exact: true }))
  await expect(page.getByTestId("change-done")).toBeVisible()
  await expect(toastTitle(page, "Finding accepted")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(tab(page, "Open (9)"), "its row is gone, so the tabs have the focus").toBeFocused()

  await page.keyboard.press("ArrowRight")
  await expect(tab(page, "Accepted (3)")).toBeFocused()
  await expect(page).toHaveURL(/\?tab=accepted$/)
  await press(page, row(page, FORGED))
  await expect(sheet.getByText("By admin on Dec 22, 2026 until Jan 31, 2027")).toBeVisible()
  await expect(sheet.getByText("The provider drops them")).toBeVisible()
  await press(page, sheet.getByRole("button", { name: "Withdraw" }))
  await expect(page.getByRole("dialog", { name: "Withdraw the acceptance" })).toBeVisible()
  await press(page, page.getByRole("button", { name: "Apply", exact: true }))
  await expect(page.getByTestId("change-done")).toBeVisible()
  await expect(toastTitle(page, "Acceptance withdrawn")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(tab(page, "Accepted (2)")).toBeFocused()

  const of = { hostId: HOST_ID, check: "net.rp-filter", object: "interface:eth0" }
  expect(controller.sent).toEqual([
    { action: "baseline.finding.accept", input: { ...of, reason: "The provider drops them", until: "2027-01-31", fingerprint: forged.fingerprint, severity: "low" } },
    { action: "baseline.finding.reopen", input: of },
  ])
})

test("keyboard: Back from the page of a remedy leads to the tab that was open", async ({ page }) => {
  await open(page, { report: signInAccepted, path: `${TAB}?tab=accepted`, m11: true })
  await press(page, row(page, SIGN_IN))
  await press(page, sheetOf(page, SIGN_IN).getByRole("link", { name: "Open Users and SSH" }))
  await expect(page).toHaveURL(new RegExp(`/hosts/${HOST_ID}/users$`))
  await expect(page.getByRole("button", { name: "Edit hardening" })).toBeVisible()
  await page.goBack()
  await expect(tab(page, "Accepted (3)")).toHaveAttribute("aria-selected", "true")
  await expect(row(page, SIGN_IN)).toBeVisible()
  await expect(page.getByRole("dialog")).toHaveCount(0)
})

test("roles: a viewer only reads, an operator also checks, and both read who can repair", async ({ page }) => {
  const read = async (title: string) => {
    await row(page, title).click()
    await expect(sheetOf(page, title)).toBeVisible()
    return sheetOf(page, title)
  }
  const close = async () => {
    await page.keyboard.press("Escape")
    await expect(page.getByRole("dialog")).toHaveCount(0)
  }

  await open(page, { scope: "read", report: fx.reportMember, editHost: (h) => ({ ...h, isLocal: false }) })
  await expect(row(page, FORGED)).toBeVisible()
  await expect(page.getByRole("button", { name: "Check now" })).toHaveCount(0)
  let sheet = await read(FORGED)
  await expect(sheet.getByText("An admin can do this: Turn the check on for every interface, now and at each start.")).toBeVisible()
  await expect(sheet.getByRole("button", { name: /^(Copy|Accept|Change|Withdraw)/ })).toHaveCount(0)
  await expect(sheet).not.toContainText("sudo")
  await close()
  sheet = await read(PROGRAM)
  await expect(sheet.getByText("An admin can see which file.")).toBeVisible()
  await expect(sheet).not.toContainText("/opt/backup")
  await close()
  sheet = await read(REDIS)
  await expect(sheet.getByText(/^An operator can do this: /)).toBeVisible()
  await expect(sheet.getByRole("link", { name: /^Open / })).toHaveCount(0)

  // No member is an operator of the controller's own host.
  await page.unrouteAll()
  await open(page, { scope: "read", report: fx.reportMember, editHost: (h) => ({ ...h, isLocal: true }) })
  await expect(page.getByText("This is the controller's own host: members can only look here.")).toBeVisible()
  sheet = await read(REDIS)
  await expect(sheet.getByText(/^An admin can do this: /)).toBeVisible()

  await page.unrouteAll()
  await open(page, { scope: "operate", report: fx.reportMember })
  await expect(page.getByRole("button", { name: "Check now" })).toBeVisible()
  sheet = await read(REDIS)
  await expect(sheet.getByRole("link", { name: "Open Firewall" })).toBeVisible()
  await expect(sheet).not.toContainText("can do this")
  await expect(sheet.getByRole("button", { name: /^(Copy|Accept|Change|Withdraw)/ })).toHaveCount(0)
  await close()
  sheet = await read(FORGED)
  await expect(sheet.getByText(/^An admin can do this: /)).toBeVisible()
  await expect(sheet).not.toContainText("sudo")
})

test("check now: waits, runs and keeps the focus, and says what came of it", async ({ page }) => {
  const controller = await open(page)
  const button = page.getByRole("button", { name: "Check now" })
  const status = header(page).getByRole("status")
  controller.onCheck = () => {
    controller.report = { ...(controller.report as Report), checking: "waiting" }
    return json({ output: { state: "started" } })
  }
  // Every check has a time of its own.
  let made = Date.parse(fx.baselineNow) - 30_000
  const ends = async (report: Report, text: string) => {
    await button.focus()
    await page.keyboard.press("Enter")
    await expect(status).toHaveText("Waiting for other hosts")
    await expect(button).toHaveAttribute("aria-busy", "true")
    await expect(button).toBeFocused()
    controller.report = { ...(controller.report as Report), checking: "running" }
    await expect(status).toHaveText("Checking, up to 4 min")
    await expect(button).toBeFocused()
    made += 1000
    controller.report = { ...report, checking: "", checkedAt: new Date(made).toISOString() }
    await expect(toastText(page, text)).toBeVisible()
    await expect(toastTitle(page, "Check finished").first()).toBeVisible()
    await expect(header(page).getByText("Checked just now")).toBeVisible()
    await expect(button).toHaveAttribute("aria-busy", "false")
    await expect(button).toBeFocused()
  }

  const gone = () => ({ findings: [], outcome: "passed" as const })
  const another = (c: Check) => ({ findings: [...c.findings, { ...c.findings[0]!, object: "interface:eth1", title: "eth1 accepts forged sender addresses" }] })
  const repaired = edited(edited(fx.reportDefault, "kernel.ptrace", gone, { low: 1 }), "updates.reboot", gone, { medium: 3 })
  const both = edited(repaired, "net.rp-filter", another, { low: 2 })
  await ends(both, "1 new finding, 2 fixed")
  await ends(both, "Nothing changed")
  await ends(repaired, "1 fixed")
  await ends(both, "1 new finding")

  controller.onCheck = () => json({ output: { state: "recent" } })
  await page.keyboard.press("Enter")
  await expect(toastTitle(page, "Checked just now")).toBeVisible()
  await expect(button).toHaveAttribute("aria-busy", "false")
  controller.onCheck = () => refusal("baseline.not_running", "The controller is starting or restoring a backup. Try again in a minute.")
  await page.keyboard.press("Enter")
  await expect(toastTitle(page, "Couldn't start the check")).toBeVisible()
  await expect(toastText(page, "The controller is starting or restoring a backup. Try again in a minute.")).toBeVisible()
  await expect(button).toBeFocused()
  expect(controller.sent).toEqual(Array(6).fill({ action: "baseline.report.check", input: { hostId: HOST_ID } }))
})

test("check now: a check that failed keeps the old report under a warning", async ({ page }) => {
  const controller = await open(page)
  controller.onCheck = () => {
    controller.report = { ...fx.reportDefault, failed: fx.reportFailed.failed }
    return json({ output: { state: "started" } })
  }
  await page.getByRole("button", { name: "Check now" }).click()
  await expect(page.getByRole("note")).toHaveText("The last check failed 2 min ago: The host did not answer in time. The next try is at 14:20.")
  await expect(page.getByRole("table", { name: "Open findings" }).getByRole("row")).toHaveCount(11)
  await expect(page.locator(".dr-toast-title")).toHaveCount(0)

  controller.report = fx.reportOffline
  await page.goto(url(TAB))
  await expect(page.getByRole("note")).toHaveText(/: The host is offline\. The next check starts as soon as it is connected\.$/)
})

test("check now: a check that a restart of the controller cuts off is not told as finished", async ({ page }) => {
  const controller = await open(page)
  const button = page.getByRole("button", { name: "Check now" })
  controller.onCheck = () => {
    controller.report = { ...fx.reportDefault, checking: "running" }
    return json({ output: { state: "started" } })
  }
  await button.click()
  await expect(header(page).getByRole("status")).toHaveText("Checking, up to 4 min")
  controller.report = "error"
  await expect(page.getByRole("main").getByRole("alert")).toContainText("Couldn't load the security check")
  controller.report = fx.reportDefault
  await expect(toastTitle(page, "The check did not finish")).toBeVisible()
  await expect(toastText(page, "It was cut off, for example by a restart of Darkpanel. Press Check now again.")).toBeVisible()
  await expect(page.locator(".dr-toast-title")).toHaveCount(1)
  await expect(header(page).getByText("Checked 3 h ago")).toBeVisible()
  await expect(button).toHaveAttribute("aria-busy", "false")
})

test("unknown: nothing reads as open while a check is unknown or the report is old", async ({ page }) => {
  const controller = await open(page, { report: fx.reportClean })
  const main = page.getByRole("main")
  const nothing = main.getByText("Nothing open", { exact: true })
  const pill = header(page).locator("[data-status]")
  await expect(nothing).toHaveCount(2)
  await expect(pill).toHaveAttribute("data-status", "ok")
  for (const [report, label, words] of [
    [fx.reportUnknown, "12 checks unknown", "Nothing open, 12 checks unknown"],
    [fx.reportPartly, "1 check unknown", "Nothing open, 1 check unknown"],
    [fx.reportOldClean, "Old report", "Nothing was open 4 d ago"],
    [fx.reportOldUnknown, "Old report", "Nothing was open 4 d ago, 12 checks unknown"],
  ] as const) {
    controller.report = report
    await page.goto(url(TAB))
    await expect(pill).toHaveText(label)
    await expect(pill).toHaveAttribute("data-status", "warn")
    await expect(main.getByRole("heading", { level: 3, name: words, exact: true })).toBeVisible()
    await expect(nothing).toHaveCount(0)
  }

  const old = fx.fleetOld.map((r) => ({ ...r, hostId: `old-${r.hostId}`, hostName: `old-${r.hostName}` }))
  controller.hosts = [...fx.fleetDefault, ...old]
  await page.goto(url("/security"))
  await expect(hostRow(page, "api-1").getByText("Nothing open", { exact: true })).toBeVisible()
  await expect(nothing).toHaveCount(1)
  await expect(hostRow(page, "cache-1").getByText("12 checks unknown")).toBeVisible()
  await expect(hostRow(page, "old-cache-1").getByText("12 checks unknown")).toBeVisible()
  await expect(hostRow(page, "old-api-1").getByText("Nothing was open")).toBeVisible()
  await expect(hostRow(page, "old-api-1").getByText("Old report")).toBeVisible()

  controller.report = fx.reportUnconfirmed
  await page.goto(url(TAB))
  await expect(main.getByRole("group", { name: "Critical: 1", exact: true })).toBeVisible()
  await expect(page.getByRole("row").filter({ hasText: REDIS }).getByText("Not confirmed")).toBeVisible()
  await row(page, REDIS).click()
  await expect(sheetOf(page, REDIS).getByText("The last check could not look again: The host did not answer in time. Last seen Dec 21.")).toBeVisible()
})

// The words of the tab for a report, and of a sheet behind one of its rows.
const { passed, notApplicable } = fx.reportClean.counts
const REPORTS: [state: string, report: Report, words: string[]][] = [
  ["not checked yet", fx.reportNever, ["Not checked yet", "The first check starts as soon as the host is connected."]],
  ["its first check failed", fx.reportFirstFailed, ["The first check failed", "The host did not answer in time. The next try is at 14:20."]],
  ["nothing open", fx.reportClean, ["Nothing open", `${passed} checks passed. ${notApplicable} do not apply here.`]],
  ["nothing open and twelve unknown", fx.reportUnknown, ["Nothing open, 12 checks unknown", "Nobody knows whether they would pass."]],
  ["some unknown beside open ones", fx.reportDefault, ["1 check could not be made"]],
  ["revoked", fx.reportRevoked, ["This host is revoked. It is not checked any more."]],
]

test("states: the tab says how the host stands", async ({ page }) => {
  const controller = await open(page, { report: "hang" })
  const main = page.getByRole("main")
  await expect(page.getByLabel("Loading the security check")).toBeVisible()
  controller.report = "error"
  await page.goto(url(TAB))
  await expect(main.getByRole("alert")).toContainText("Couldn't load the security check: The controller is busy; try again")
  controller.report = fx.reportDefault
  await main.getByRole("button", { name: "Retry" }).click()
  await expect(row(page, REDIS)).toBeVisible()
  await expect(main.getByRole("alert")).toHaveCount(0)

  for (const [state, report, words] of REPORTS) {
    controller.report = report
    await page.goto(url(TAB))
    for (const text of words) await expect(main.getByText(text, { exact: true }).first(), state).toBeVisible()
  }
  controller.report = fx.reportUnknown
  await page.goto(url(TAB))
  await main.getByRole("button", { name: "Show them" }).click()
  await expect(tab(page, "Unknown (12)")).toHaveAttribute("aria-selected", "true")
  await expect(tab(page, "Unknown (12)")).toBeFocused()
  await expect(page.getByRole("table", { name: "Checks" }).getByRole("row")).toHaveCount(13)
})

// asModule is web-1 with the security check in another state.
const asModule = (state: Partial<Host["modules"][number]>) => (h: Host): Host => ({ ...h, modules: h.modules.map((m) => (m.id === "baseline" ? { ...m, ...state } : m)) })

test("states: a module that is off offers Enable to admins, an older agent has no tab", async ({ page }) => {
  const tabs = page.getByRole("navigation", { name: "Page sections" })
  await open(page, { editHost: asModule({ enabled: false }) })
  await expect(page.getByRole("heading", { name: "Off on this host" })).toBeVisible()
  await expect(page.getByText("Turning it on checks this host once a day. It changes nothing.")).toBeVisible()
  await expect(page.getByRole("button", { name: "Enable", exact: true })).toBeVisible()
  await expect(tabs.getByRole("link", { name: "Security", exact: true })).toBeVisible()

  await page.unrouteAll()
  await open(page, { scope: "read", editHost: asModule({ enabled: false }) })
  await expect(page.getByRole("heading", { name: "Off on this host" })).toBeVisible()
  await expect(page.getByRole("button", { name: "Enable", exact: true })).toHaveCount(0)

  // An agent that was always older, one that was put back, and an older one on
  // whose host an admin turned the module off.
  for (const state of [{ enabled: false, checkedAt: null }, { enabled: true }, { enabled: false }]) {
    await page.unrouteAll()
    await open(page, { editHost: asModule({ available: false, reason: "not reported by the host yet", ...state }) })
    await expect(page.getByRole("heading", { name: "This host's agent is too old for the security check" })).toBeVisible()
    await expect(page.getByRole("button", { name: "Enable", exact: true })).toHaveCount(0)
    await expect(tabs.getByRole("link", { name: "Overview", exact: true })).toBeVisible()
    await expect(tabs.getByRole("link", { name: "Security", exact: true })).toHaveCount(0)
    await page.getByRole("link", { name: "Open the overview" }).click()
    await expect(page).toHaveURL(new RegExp(`/hosts/${HOST_ID}$`))
  }
})

test("states: the page Security says why a host has no report", async ({ page }) => {
  // The controller's second host is offline.
  const editHost = (h: Host) => (h.online ? h : { ...h, id: "build-2", name: "build-2" })
  const controller = await open(page, { path: "/security", hosts: "hang", editHost })
  const main = page.getByRole("main")
  await expect(page.getByLabel("Loading the hosts")).toBeVisible()
  controller.hosts = "error"
  await page.goto(url("/security"))
  await expect(main.getByRole("alert")).toContainText("Couldn't load the security checks: The controller is busy; try again")
  controller.hosts = fx.fleetUnchecked
  await main.getByRole("button", { name: "Retry" }).click()
  for (const [name, words] of [
    ["build-1", "Not checked yet"],
    ["build-2", "Offline, never checked"],
    ["build-3", "Waiting"],
    ["db-2", "Check failed"],
    ["legacy-1", "Update this host's agent"],
    ["lab-1", "Turned off on this host"],
    ["mail-1", "Not enrolled yet"],
    ["old-1", "Revoked"],
  ] as const) {
    await expect(hostRow(page, name).getByText(words, { exact: true }), name).toBeVisible()
  }
  await expect(hostRow(page, "legacy-1").getByRole("link", { name: "Update this host's agent" })).toHaveAttribute("href", "/hosts/legacy-1")
  await hostRow(page, "db-2").getByRole("button", { name: "Why the check of db-2 failed" }).click()
  await expect(page.getByRole("tooltip")).toHaveText("The host did not answer in time.")
})

test("states: the form says what is wrong, and what a refusal is about", async ({ page }) => {
  const controller = await open(page)
  const changed = "The finding has changed since you opened it. Look at it again before you accept it."
  const three = edited(fx.reportDefault, "ssh.password", (c) => ({ findings: c.findings.map((f) => ({ ...f, value: "anna, deploy, olga", fingerprint: "0123456789abcdef" })) }), {})
  controller.onPlan = (action, { fingerprint }) => {
    if (fingerprint === "0123456789abcdef") return planOf(action)
    controller.report = three
    return refusal("baseline.finding_changed", changed)
  }
  await row(page, SIGN_IN).click()
  await sheetOf(page, SIGN_IN).getByRole("button", { name: "Accept…" }).click()
  const form = page.getByRole("dialog", { name: "Accept this finding" })
  const [reason, day, review] = [form.getByLabel("Reason"), form.getByLabel("Ends on"), form.getByRole("button", { name: "Review change" })]
  await day.fill("2026-12-22")
  await review.click()
  await expect(reason).toHaveAccessibleDescription("Say why this is fine here")
  await expect(reason).toBeFocused()
  await expect(day).toHaveAccessibleDescription("Choose a day from Dec 23 on")

  // A browser tells the page nothing of a day that is typed only in part. Typing
  // starts at the month only where the field did not have the focus.
  await day.fill("")
  await reason.fill("Office only")
  await day.pressSequentially("0131")
  await review.click()
  await expect(day).toHaveAccessibleDescription("Enter a whole date that exists, or leave it empty")
  expect(controller.sent).toEqual([])

  await reason.fill("Office only")
  await day.pressSequentially("01312027")
  await expect(day).toHaveValue("2027-01-31")
  await review.click()
  await expect(form.getByRole("alert")).toHaveText(changed)
  await expect(form.getByText("anna, deploy, olga", { exact: true })).toBeVisible()
  await review.click()
  await expect(page.getByLabel("Planned changes")).toBeVisible()
  const { fingerprint } = fx.reportDefault.checks.find((c) => c.id === "ssh.password")!.findings[0]!
  expect(controller.sent.map(({ input }) => input.fingerprint)).toEqual([fingerprint, "0123456789abcdef"])
})

test("states: a finding says why its acceptance ended", async ({ page }) => {
  await open(page, { report: fx.reportReopened })
  for (const [title, words] of [
    ["3 accounts can sign in over SSH with a password", "The acceptance by mia ended on Dec 22, 2026: the value changed"],
    ["2 security updates wait, the oldest for 8 days", "The acceptance by mia ended on Dec 21, 2026: it became more severe"],
    ["Container traefik can control Docker", "The acceptance by mia ended on Dec 21, 2026: its last day passed"],
    ["Container wireguard has the rights of the host", "The acceptance by mia ended on Dec 22, 2026: it was withdrawn"],
  ] as const) {
    await row(page, title).click()
    await expect(sheetOf(page, title).getByText(words, { exact: true })).toBeVisible()
    await page.keyboard.press("Escape")
    await expect(page.getByRole("dialog")).toHaveCount(0)
  }
})

test("fleet: the worst host first, a filter from ten hosts on, and the way to its tab", async ({ page }) => {
  const at = (rows: Row[]) => rows.map((r) => (r.hostName === "web-1" ? { ...r, hostId: HOST_ID } : r))
  const controller = await open(page, { path: "/", hosts: at(fx.fleetDefault) })
  await page.locator('a[href="/security"]').click()
  await expect(page.getByRole("heading", { level: 1, name: "Security" })).toBeVisible()
  await expect(hostNames(page)).toHaveText(["web-1", "web-2", "db-1", "edge-1", "cache-1", "api-1"])
  const filter = page.getByRole("textbox", { name: "Filter hosts" })
  await expect(filter).toHaveCount(0)

  controller.hosts = at([...fx.fleetDefault, ...fx.fleetUnchecked])
  await page.goto(url("/security"))
  await expect(hostNames(page)).toHaveCount(14)
  await expect(hostNames(page).first()).toHaveText("web-1")
  for (const [tile, n] of [["Hosts with critical or high findings", 3], ["Hosts with unknown checks", 4], ["Hosts not checked", 6]] as const) {
    await expect(page.getByRole("group", { name: `${tile}: ${n}`, exact: true })).toBeVisible()
  }
  await filter.fill("web")
  await expect(hostNames(page)).toHaveText(["web-1", "web-2"])
  await filter.fill("mars")
  await expect(page.getByRole("heading", { name: "No host matches “mars”" })).toBeVisible()
  await page.getByRole("button", { name: "Clear filter" }).click()
  await expect(filter).toBeFocused()
  await expect(hostNames(page)).toHaveCount(14)

  await press(page, page.getByRole("table", { name: "Hosts" }).getByRole("link", { name: "web-1", exact: true }))
  await expect(page).toHaveURL(new RegExp(`${TAB}$`))
  await expect(row(page, REDIS)).toBeVisible()
})

test("fleet: who has no host is told what to do, and no reports are asked for", async ({ page }) => {
  const hosts = /\/actions\/core\.host\.list\/v1\/read$/
  const controller = await open(page, { path: "/audit", scope: "read" })
  await page.route(hosts, (r) => r.fulfill(refusal("auth.forbidden", "You may not read any host.", 403)))
  await page.goto(url("/security"))
  await expect(page.getByRole("heading", { name: "No hosts yet" })).toBeVisible()
  await expect(page.getByText("An admin can give you access to hosts.")).toBeVisible()
  expect(controller.sent).toEqual([])

  await page.unrouteAll()
  const admin = await open(page, { path: "/audit" })
  await page.route(hosts, (r) => r.fulfill(json({ output: { hosts: [] } })))
  await page.goto(url("/security"))
  await expect(page.getByRole("heading", { name: "No hosts yet" })).toBeVisible()
  await expect(page.getByRole("link", { name: "Add host" })).toHaveAttribute("href", "/")
  expect(admin.sent).toEqual([])

  // The last host went after the list of hosts was read.
  await page.unrouteAll()
  await open(page, { path: "/security", hosts: [] })
  await expect(page.getByRole("heading", { name: "No hosts yet" })).toBeVisible()
  await expect(page.getByRole("button", { name: "Clear filter" })).toHaveCount(0)
})
