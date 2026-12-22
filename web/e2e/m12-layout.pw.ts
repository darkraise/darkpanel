import { mkdirSync } from "node:fs"
import { expect, test, type Page, type Route } from "@playwright/test"
import * as m12 from "../src/modules/m12-fixtures"
import { HOST_ID, mockApi } from "./fixtures"
import { axeScan, clipped, escaping, overprinted, settle, squeezed } from "./page-checks"

// The M12 screens in every state of the state matrix (UX-10), at every
// viewport and theme of the UI profile. Each state is audited for sideways
// scroll, cut text and WCAG 2.1 AA, and saved as
// <screen>-<state>-<width>-<theme>.png.
const VIEWPORTS = [{ width: 375, height: 812 }, { width: 768, height: 1024 }, { width: 1440, height: 900 }] as const
const THEMES = ["light", "dark"] as const
type Here = { vp: (typeof VIEWPORTS)[number]; theme: (typeof THEMES)[number] }
const EVIDENCE = "../.dforge/ui-ux/m12"
const url = (path: string) => `http://127.0.0.1:${process.env.E2E_PORT}${path}`

test.describe.configure({ timeout: 180_000 })
test.beforeAll(() => void mkdirSync(EVIDENCE, { recursive: true }))

const json = (body: unknown, status = 200) => ({ status, contentType: "application/json", body: JSON.stringify(body) })
const busy = json({ type: "about:blank", title: "Unavailable", status: 503, detail: "The controller is busy; try again", code: "unavailable" }, 503)

async function boot(page: Page, here: Here, m12Scope?: true | "operate" | "read") {
  await page.setViewportSize(here.vp)
  await page.addInitScript((mode) => localStorage.setItem("mode", mode), here.theme)
  await mockApi(page, { signedIn: true, m12: m12Scope })
  await page.route(/\/api\/v1\/events$/, (route) => route.fulfill({ status: 200, contentType: "text/event-stream", body: "retry: 200\n\n" }))
}

// answerRead answers one read from now on: "hang" leaves it loading, "error"
// refuses it, anything else is its output.
async function answerRead(page: Page, name: string, output: unknown) {
  const route = new RegExp(`/actions/${name.replace(/\./g, "\\.")}/v1/read$`)
  await page.unroute(route)
  await page.route(route, (r: Route) => (output === "hang" ? undefined : r.fulfill(output === "error" ? busy : json({ output }))))
}

// snap audits and saves the settled view. The shell scrolls inside its own
// container, so a page without a dialog is shot in a window as tall as its
// content, at most 5000 px.
async function snap(page: Page, here: Here, screen: string, state: string) {
  const name = `${screen}-${state}-${here.vp.width}-${here.theme}`
  await settle(page)
  expect.soft(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), `${name}: no sideways page scroll`).toBe(true)
  expect.soft(await escaping(page), `${name}: nothing runs past the viewport outside a scroll box`).toEqual([])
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
  const grown = need > here.vp.height
  if (grown) {
    await page.setViewportSize({ width: here.vp.width, height: Math.min(need, 5000) })
    await settle(page)
  }
  await page.screenshot({ path: `${EVIDENCE}/${name}.png` })
  if (grown) await page.setViewportSize(here.vp)
}

// 40 destinations with the longest names (48 characters) and long locations,
// each used by six hosts, some unknown to the host list and shown by their id.
const destinationsWorst = Array.from({ length: 40 }, (_, i) => ({
  ...m12.destinationsDefault[i % 3]!,
  id: `dst-w${i}`,
  name: `Destination ${String(i).padStart(2, "0")} ${"x".repeat(33)}`,
  location: `s3:https://s3.eu-central-1.amazonaws.com/acme-${"nightly-".repeat(8)}`,
  hosts: Array.from({ length: 6 }, (_, h) => `01JE0000000000000000000W${String(h).padStart(2, "0")}`),
  outOfDate: i % 2 === 0 ? ["01JE0000000000000000000W00", "01JE0000000000000000000W01"] : [],
}))

const probes: [string, string | undefined][] = [
  ["reachable", undefined],
  ["unauthorised", "Fatal: unable to open config file: Stat: Access Denied."],
  ["host_key_mismatch", "subprocess ssh: Host key verification failed."],
  ["unreachable", `Fatal: unable to open repository at s3:https://s3.eu-central-1.amazonaws.com/acme-backups/${"nightly-".repeat(12)}: dial tcp: i/o timeout`],
]

for (const theme of THEMES) {
  for (const vp of VIEWPORTS) {
    const here = { vp, theme }

    // UI-1, UX-2: the backup destinations page, its forms and its test.
    test(`destinations ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "destinations", state)
      const list = async (output: unknown) => {
        await answerRead(page, "backups.destination.list", output)
        await page.goto(url("/settings/backup-destinations"))
      }
      const menu = async (name: string, item: string) => {
        await page.getByRole("button", { name: `Actions for ${name}` }).click()
        await page.getByRole("menuitem", { name: item, exact: true }).click()
      }
      await boot(page, here)

      await list("hang")
      await expect(page.getByLabel("Loading the destinations")).toBeVisible()
      await shot("loading")
      await list("error")
      await expect(page.getByRole("button", { name: "Retry" })).toBeVisible()
      await shot("error")
      await list({ destinations: [] })
      await expect(page.getByText("No backup destinations yet")).toBeVisible()
      await shot("empty")
      await list({ destinations: destinationsWorst })
      await expect(page.getByText(destinationsWorst[39]!.name)).toBeVisible()
      if (vp.width === 1440) await expect(page.getByRole("button", { name: `Actions for ${destinationsWorst[0]!.name}` }), "the row menu needs no sideways scroll").toBeInViewport({ ratio: 1 })
      await shot("worst")
      await page.getByRole("button", { name: `Actions for ${destinationsWorst[0]!.name}` }).click()
      await shot("worst-menu")
      await list({ destinations: m12.destinationsDefault })
      await expect(page.getByText("Storage box").first()).toBeVisible()
      await shot("default")

      await page.getByRole("button", { name: "Actions for Offsite S3" }).click()
      await expect(page.getByRole("menuitem", { name: /Delete/ })).toContainText("Used by web-1, db-1")
      await shot("menu")
      await page.keyboard.press("Escape")

      for (const [name, state] of [["Offsite S3", "s3"], ["Backblaze archive", "b2"], ["Storage box", "sftp"]] as const) {
        await menu(name, "Edit")
        const form = page.getByRole("dialog", { name: `Edit destination ${name}` })
        await expect(form.getByLabel("Name")).toHaveValue(name)
        await shot(`form-${state}`)
        await form.getByRole("button", { name: "Cancel" }).click()
        await expect(form).toBeHidden()
      }

      await page.getByRole("button", { name: "Add destination" }).click()
      const add = page.getByRole("dialog", { name: "Add a backup destination" })
      await add.getByRole("button", { name: "Review change" }).click()
      await expect(add.getByText("Enter the bucket.")).toBeVisible()
      await shot("form-errors")
      await add.getByRole("button", { name: "Cancel" }).click()
      await expect(add).toBeHidden()

      await menu("Offsite S3", "Test")
      const dialog = page.getByRole("dialog", { name: "Test Offsite S3" })
      for (const [result, detail] of probes) {
        await answerRead(page, "backups.destination.test", { result, detail })
        await dialog.getByRole("button", { name: /^Test/ }).click()
        await expect(dialog.locator("[data-status]")).toHaveText(new RegExp(result.replace(/_/g, " "), "i"))
        await shot(`test-${result.replace(/_/g, "-")}`)
      }
    })

    // UI-2, UX-1, UX-4: the Backups tab, a plan's runs, the recovery kit and
    // the snapshot browser.
    test(`backups ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "backups", state)
      const tab = url(`/hosts/${HOST_ID}/backups`)
      const answers = async (over: { repos?: unknown; plans?: unknown; snapshots?: unknown }) => {
        await answerRead(page, "backups.repo.list", over.repos ?? { repos: m12.reposDefault })
        await answerRead(page, "backups.plan.list", over.plans ?? { plans: m12.plansDefault })
        await answerRead(page, "backups.snapshot.list", over.snapshots ?? { snapshots: m12.snapshotsDefault })
        await page.goto(tab)
      }
      await boot(page, here, true)

      await answers({ repos: "hang" })
      await expect(page.getByLabel("Loading the repositories")).toBeVisible()
      await shot("loading")
      await answers({ plans: "hang", snapshots: "hang" })
      await expect(page.getByLabel("Loading the snapshots")).toBeVisible()
      await shot("loading-tables")
      await answers({ repos: "error" })
      await expect(page.getByRole("button", { name: "Retry" })).toBeVisible()
      await shot("error")
      await answers({ plans: "error", snapshots: "error" })
      await expect(page.getByRole("button", { name: "Retry" })).toHaveCount(2)
      await shot("error-tables")
      await answers({ repos: { repos: [] }, plans: { plans: [] } })
      await expect(page.getByText("No repository on this host")).toBeVisible()
      await shot("no-repository")
      await answers({ plans: { plans: [] } })
      await expect(page.getByText("No backup plans yet")).toBeVisible()
      await shot("no-plans")
      await answers({ plans: { plans: m12.plansRunning } })
      await expect(page.getByText("Running")).toBeVisible()
      await shot("running")
      await answers({ snapshots: { snapshots: m12.snapshotsRebuilt } })
      await expect(page.getByText("Not confirmed complete")).toHaveCount(2)
      await shot("unconfirmed")

      await answers({ repos: { repos: m12.reposWorst }, plans: { plans: m12.plansWorst }, snapshots: { snapshots: m12.snapshotsWorst.slice(0, 200), cursor: "page-2" } })
      await expect(page.getByRole("button", { name: "Show more" })).toBeVisible()
      await expect(page.getByText("Credentials out of date")).toBeVisible()
      const lastPlan = page.getByRole("button", { name: `Actions for ${m12.plansWorst[0]!.slug}` })
      if (vp.width === 1440) await expect(lastPlan, "the row menu needs no sideways scroll").toBeInViewport({ ratio: 1 })
      await shot("worst")

      await answers({})
      await expect(page.getByRole("link", { name: "Browse snapshot a81d33e0" })).toBeVisible()
      await shot("default")
      await page.getByRole("button", { name: "Actions for Offsite S3" }).click()
      await expect(page.getByRole("menuitem", { name: /Forget/ })).toContainText("Used by 3 plans")
      await shot("menu-repository")
      await page.keyboard.press("Escape")
      await page.getByRole("button", { name: "Actions for nightly-files" }).click()
      await shot("menu-plan")
      await page.keyboard.press("Escape")

      await answerRead(page, "backups.run.list", { runs: m12.runsDefault.filter((r) => r.plan === "databases"), cursor: "", module: "on", plans: [] })
      await page.getByRole("button", { name: "View runs of databases" }).click()
      await expect(page.getByText("The run failed: backups.no_space")).toBeVisible()
      await shot("failed-run")

      await page.route(/\/actions\/backups\.repo\.reveal\/v1\/reveal$/, (r) => r.fulfill(json({ value: m12.recoveryKit })))
      await page.getByRole("button", { name: "Actions for Offsite S3" }).click()
      await page.getByRole("menuitem", { name: "Reveal recovery kit" }).click()
      await expect(page.getByRole("dialog", { name: "Recovery kit of web-1" })).toBeVisible()
      await shot("kit")
      await page.keyboard.press("Escape")
      await expect(page.getByRole("dialog")).toBeHidden()

      const browser = `/hosts/${HOST_ID}/backups/snapshots/dst-01/a81d33e0f2c4`
      await page.getByRole("link", { name: "Browse snapshot a81d33e0" }).click()
      await expect(page.getByRole("table", { name: "Folder entries" })).toBeVisible()
      await page.getByRole("link", { name: "config/" }).click()
      await expect(page.getByRole("navigation", { name: "Path" }).getByText("config")).toBeVisible()
      await shot("browser")
      await answerRead(page, "backups.snapshot.ls", {
        path: "/",
        entries: Array.from({ length: 30 }, (_, i) => ({ name: `${"tenant-".repeat(30)}${i}`, type: i % 2 === 0 ? "dir" : "file", size: 9_400_000_000, mtime: "2026-12-01T00:00:00Z" })),
        cursor: "page-2",
      })
      await page.goto(url(`${browser}?path=${encodeURIComponent(`/srv/${"nightly-".repeat(20)}/${"tenant-".repeat(20)}`)}`))
      await expect(page.getByRole("button", { name: "Show more" })).toBeVisible()
      await shot("browser-worst")
    })

    // UX-1: what a viewer and an operator see of the Backups tab.
    test(`backups roles ${vp.width} ${theme}`, async ({ page }) => {
      for (const scope of ["read", "operate"] as const) {
        await page.unrouteAll({ behavior: "ignoreErrors" })
        await boot(page, here, scope)
        await answerRead(page, "backups.repo.list", { repos: [{ ...m12.reposDefault[0], location: undefined }] })
        await page.goto(url(`/hosts/${HOST_ID}/backups`))
        await expect(page.getByRole("table", { name: "Snapshots" })).toBeVisible()
        await expect(page.getByRole("button", { name: /^Actions for/ })).toHaveCount(0)
        await expect(page.getByRole("button", { name: /^Run now/ })).toHaveCount(scope === "read" ? 0 : 3)
        await snap(page, here, "backups", scope === "read" ? "viewer" : "operator")
      }
    })
  }
}
