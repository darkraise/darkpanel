import { mkdirSync } from "node:fs"
import { expect, test, type Page, type Route } from "@playwright/test"
import type { DiffLine, Host, Problem } from "../src/api/types"
import * as m12 from "../src/modules/m12-fixtures"
import { dockerOf, HOST_ID, mockApi } from "./fixtures"
import { axeScan, clipped, escaping, overprinted, settle, squeezed } from "./page-checks"
import { discardForm } from "./forms"

// The M12 screens in every state of the state matrix (UX-10), at every
// viewport and theme of the UI profile. Each state is audited for sideways
// scroll, cut text and WCAG 2.1 AA, and saved as
// <screen>-<state>-<width>-<theme>.png.
const VIEWPORTS = [{ width: 375, height: 812 }, { width: 768, height: 1024 }, { width: 1440, height: 900 }] as const
const THEMES = ["light", "dark"] as const
type Here = { vp: (typeof VIEWPORTS)[number]; theme: (typeof THEMES)[number] }
const EVIDENCE = `${process.env.SHOTS_DIR ?? "node_modules/.playwright-results"}/m12`
const url = (path: string) => `http://127.0.0.1:${process.env.E2E_PORT}${path}`

test.describe.configure({ timeout: 180_000 })
test.beforeAll(() => void mkdirSync(EVIDENCE, { recursive: true }))

const json = (body: unknown, status = 200) => ({ status, contentType: "application/json", body: JSON.stringify(body) })
const busy = json({ type: "about:blank", title: "Unavailable", status: 503, detail: "The controller is busy; try again", code: "unavailable" }, 503)

async function boot(page: Page, here: Here, m12Scope?: true | "operate" | "read", editHost?: (h: Host) => Host) {
  await page.setViewportSize(here.vp)
  await page.addInitScript((mode) => localStorage.setItem("mode", mode), here.theme)
  await mockApi(page, { signedIn: true, m12: m12Scope, editHost })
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
// Those of every other one stand in all the states there are.
const worstHosts = Array.from({ length: 6 }, (_, h) => `01JE0000000000000000000W${String(h).padStart(2, "0")}`)
const destinationsWorst = Array.from({ length: 40 }, (_, i) => ({
  ...m12.destinationsDefault[i % 3]!,
  id: `dst-w${i}`,
  name: `Destination ${String(i).padStart(2, "0")} ${"x".repeat(33)}`,
  location: `s3:https://s3.eu-central-1.amazonaws.com/acme-${"nightly-".repeat(8)}`,
  hosts: worstHosts,
  outOfDate: [],
  ...(i % 2 === 0 && {
    elsewhere: worstHosts.slice(0, 1),
    credentialsWithheld: worstHosts.slice(0, 3),
    newerCredentials: worstHosts.slice(3, 4),
    outOfDate: worstHosts.slice(4),
  }),
}))

const probes: [string, string | undefined][] = [
  ["reachable", undefined],
  ["unauthorised", "Fatal: unable to open config file: Stat: Access Denied."],
  ["host_key_mismatch", "No ED25519 host key is known for [nas.example.com]:2222 and you have requested strict checking.\r\nHost key verification failed."],
  ["unreachable", `Fatal: unable to open repository at s3:https://s3.eu-central-1.amazonaws.com/acme-backups/${"nightly-".repeat(12)}: dial tcp: i/o timeout`],
]

// One stack for each thing a row says in words.
const stackStates: m12.M12Stack[] = Object.entries<Partial<m12.M12Stack>>({
  new: { deployed: "", head: "", behind: null, running: 0, containers: 0, fetchedAt: "", fetchResult: "" },
  ready: { deployed: "", behind: null, running: 0, containers: 0 },
  deploying: { ...m12.stacksBehind[0]!, auto: { ...m12.stacksBehind[0]!.auto!, result: "started" } },
  stopped: { ...m12.stacksBehind[0]!, running: 1 },
  "key-revoked": { fetchResult: "auth_failed" },
  "went-back": { head: m12.stackDetail.head, behind: 0, fetchResult: "timeout" },
  blind: { deployed: m12.stackDetail.head, behind: null, running: null, containers: null, trusted: true },
}).map(([name, over]) => ({ ...m12.stacksDefault[0]!, ...over, name }))

const short = (commit: string) => commit.slice(0, 7)
// The agent's plan of a deploy: the commits, newest first, then the services.
const deployPlan = (commits: { hash: string; subject: string }[]) => [
  { op: "+", text: `commit ${short(m12.stackDetail.deployed)} → ${short(commits[0]!.hash)}: ${commits.length} commits` },
  ...commits.map((c) => ({ op: " ", text: `${short(c.hash)} ${c.subject}` })),
  { op: "~", text: `commit ${short(commits[0]!.hash)} takes the place of what a container or somebody on the host wrote in the checkout: conf/app.ini, state.json; it is moved to /var/lib/darkpanel-data/stacks/shop/replaced first, and back by a rollback or an undo` },
  { op: "+", text: "service api: configuration changed (healthcheck, volumes)" },
  { op: "+", text: "service redis: image changed" },
  { op: " ", text: "service web is unchanged" },
  { op: " ", text: `when the containers do not run healthy within 2 minutes, commit ${short(m12.stackDetail.deployed)} and the images the services ran are put back; an undo does the same` },
]

// answerImages answers the image updates and the containers and projects they
// tell of.
async function answerImages(page: Page, updates: m12.M12ImageUpdates, read: unknown = updates) {
  await answerRead(page, "docker.images.updates", read)
  for (const [name, list] of Object.entries(dockerOf(updates))) {
    const route = new RegExp(`/resources/docker/${name}$`)
    await page.unroute(route)
    await page.route(route, (r) => r.fulfill(json({ [name]: list })))
  }
}

// 40 containers with 60-character names in 20 projects: every state, and an
// automatic update that ended in every way.
const imagesWorst: m12.M12ImageUpdates = {
  ...m12.imagesEvery,
  references: m12.imagesEvery.references.map((r) => ({ ...r, projects: Array.from({ length: 20 }, (_, i) => `project-${"x".repeat(50)}-${i}`).filter((_, i) => i % m12.imagesEvery.references.length === m12.imagesEvery.references.indexOf(r)) })),
  containers: Array.from({ length: 40 }, (_, i) => ({ ...m12.imagesEvery.containers[i % m12.imagesEvery.containers.length]!, name: `container-${"x".repeat(47)}-${i}`, project: `project-${"x".repeat(50)}-${i % 20}` })),
  projects: Array.from({ length: 20 }, (_, i) => ({
    ...m12.imagesEvery.projects[3]!,
    project: `project-${"x".repeat(50)}-${i}`,
    owner: (["docker", "stacks"] as const)[i % 2]!,
    target: `project-${"x".repeat(50)}-${i}`,
    lastAttempt: { ...m12.imagesEvery.projects[3]!.lastAttempt!, result: ["started", "succeeded", "failed", "refused"][i % 4]!, code: i % 4 < 2 ? "" : "docker.compose_config_changed", changeId: i % 4 === 3 ? "" : "change-1" },
  })),
}

// restoring boots the Backups tab and answers what the restore dialog asks: with
// the plan of diff, or with refusal, which can leave it waiting, and with a change
// that ended as ended says, which the event stream tells all the time. tall
// pictures a dialog in a window of height, where it need not scroll.
async function restoring(page: Page, here: Here, screen: string, height: number) {
  await boot(page, here, true)
  await page.route(/\/api\/v1\/events$/, (r) => r.fulfill({ status: 200, contentType: "text/event-stream", body: `retry: 200\nevent: change\ndata: ${JSON.stringify({ changeId: "change-restore", action: "backups.restore.inplace", state: "completed" })}\n\n` }))
  const change = { id: "change-restore", hostId: HOST_ID, action: "backups.restore.copy", version: 1, class: "compensable", state: "applying", actor: "user:admin", createdAt: m12.m12Now, updatedAt: m12.m12Now, revertDeadline: null, output: null as unknown, error: null as unknown, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null }
  const answer = { refusal: null as Problem | "hang" | null, diff: null as DiffLine[] | null, ended: {} as Partial<typeof change> }
  const plans: Record<string, [diff: DiffLine[], confirmation: string | null]> = {
    "backups.restore.copy": [[{ op: "+", text: "a copy of snapshot a81d33e0 in a new directory under /var/lib/darkpanel-data/restores" }], null],
    "backups.restore.delete": [[{ op: "-", text: `the restored copy ${m12.restoreCopyResult.path} and everything in it (297 MiB)` }], m12.restoreCopyResult.id],
    "backups.restore.inplace": [
      [
        { op: "~", text: "volume shop_uploads (/var/lib/docker/volumes/shop_uploads/_data) becomes what snapshot c02e9f17 of 2026-12-12T02:40:00Z holds; files that the snapshot does not hold are deleted" },
        { op: "~", text: "the running containers that use the volume are stopped meanwhile and started again: shop-web-1, shop-worker-1" },
        { op: "+", text: "a pre-restore snapshot of what is overwritten, kept 30 days, to restore back from" },
      ],
      "nightly-files",
    ],
  }
  await page.route(/\/actions\/backups\.restore\.(copy|inplace|delete)\/v1\/plan$/, (r) => {
    const { refusal } = answer
    if (refusal === "hang") return
    if (refusal !== null) return r.fulfill(json(refusal, refusal.status))
    const action = /actions\/([^/]+)/.exec(r.request().url())![1]!
    const [diff, confirmation] = plans[action]!
    return r.fulfill(json({ planId: "plan-restore", hostId: HOST_ID, action, version: 1, inputHash: "sha256:fixture", diff: answer.diff ?? diff, guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation }))
  })
  await page.route(/\/actions\/backups\.restore\.(copy|inplace)\/v1\/apply$/, (r) => r.fulfill(json(change, 202)))
  await page.route(/\/api\/v1\/changes\/change-restore$/, (r) => r.fulfill(json({ ...change, ...answer.ended })))
  const open = async (id: string, mode?: string, snapshots: unknown = m12.snapshotsDefault) => {
    await answerRead(page, "backups.snapshot.list", { snapshots })
    await page.goto(url(`/hosts/${HOST_ID}/backups`))
    await page.getByRole("button", { name: `Restore snapshot ${id}` }).click()
    await expect(page.getByRole("dialog", { name: "Restore a snapshot" })).toBeVisible()
    if (mode !== undefined) await page.getByRole("radio", { name: mode }).click()
  }
  const review = () => page.getByRole("button", { name: "Review change" }).click()
  const apply = async () => {
    await review()
    const phrase = page.getByLabel("Type nightly-files to confirm")
    await expect(page.getByLabel("Planned changes")).toBeVisible()
    if ((await phrase.count()) > 0) await phrase.fill("nightly-files")
    const button = page.getByRole("button", { name: /^(Apply|Restore)$/ })
    await expect(button).toBeEnabled()
    await button.click()
  }
  const shot = (state: string) => snap(page, here, screen, state)
  const tall = async (state: string) => {
    await page.setViewportSize({ width: here.vp.width, height })
    await shot(state)
    await page.setViewportSize(here.vp)
  }
  return { answer, open, review, apply, shot, tall }
}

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
      // The page links to a host of the fleet, such as one whose repository is elsewhere.
      await boot(page, here, undefined, (h) => (h.name === "db-1" ? { ...h, name: "app-2" } : h))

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

      await list({ destinations: m12.destinationsRestored })
      await expect(page.getByRole("link", { name: "Set up again on web-1" })).toHaveCount(2)
      await expect(page.getByRole("link", { name: "Compare the location on app-2" })).toBeVisible()
      await shot("hosts")
      await page.getByRole("button", { name: "About: No new credentials for web-1" }).first().click()
      await expect(page.getByText(/Revoke a host you do not know/).first()).toBeVisible()
      await shot("hosts-tip")
      await page.keyboard.press("Escape")
      const planned = (action: string, diff: object[], confirmation: string | null) =>
        json({ planId: `plan-${action}`, hostId: null, action: `backups.destination.${action}`, version: 1, inputHash: "sha256:fixture", diff, guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation })
      const refused = (path: string, message: string) =>
        json({ type: "about:blank", title: "Invalid input", status: 422, code: "request.invalid_input", detail: "the destination settings are invalid", errors: [{ path, message }] }, 422)
      await page.route(/\/actions\/backups\.destination\.delete\/v1\/plan$/, (r) =>
        r.fulfill(planned("delete", [{ op: "-", text: "b2 destination Backblaze archive" }, { op: " ", text: "given up without word from them that they forgot their repository, so they may need the password again: old-1, web-1" }], "Backblaze archive")),
      )
      await page.route(/\/actions\/backups\.destination\.update\/v1\/plan$/, (r) => {
        const { sftp, withhold } = (r.request().postDataJSON() as { input: { sftp?: object; withhold?: string[] } }).input
        if (sftp !== undefined) return r.fulfill(refused("/newKeyPair", m12.newKeyPairRefusal))
        return r.fulfill(withhold === undefined ? planned("update", m12.planRestored, null) : refused("/withhold/0", m12.withholdRefusal))
      })
      await menu("Backblaze archive", "Delete")
      await expect(page.getByText(/^Darkpanel holds no password for web-1/)).toBeVisible()
      await expect(page.getByLabel("Type Backblaze archive to confirm")).toBeVisible()
      await shot("give-up")
      await page.keyboard.press("Escape")
      await expect(page.getByRole("dialog")).toBeHidden()
      for (const [name, way, state] of [["Offsite S3", "Enter the current key", "s3"], ["Storage box", "Make a new key pair", "sftp"]] as const) {
        await page.getByRole("button", { name: `${way} of ${name}` }).click()
        const form = page.getByRole("dialog", { name: `Edit destination ${name}` })
        await form.getByRole("button", { name: "Review change" }).click()
        await expect(form.locator("[aria-invalid=true]")).toBeFocused()
        await shot(`form-newer-${state}`)
        await form.getByRole("button", { name: "Cancel" }).click()
        await expect(form).toBeHidden()
      }
      await menu("Offsite S3", "Edit")
      const edit = page.getByRole("dialog", { name: "Edit destination Offsite S3" })
      await edit.getByLabel("Secret access key").fill("the-current-key")
      await edit.getByRole("button", { name: "Review change" }).click()
      await expect(page.getByLabel("Planned changes")).toContainText("name the host in withhold")
      await shot("plan-restored")
      await page.keyboard.press("Escape")
      await edit.getByRole("button", { name: "Withhold the credentials from a host" }).click()
      await edit.getByRole("checkbox", { name: "db-1" }).click()
      await shot("form-withhold")
      await edit.getByRole("button", { name: "Review change" }).click()
      await expect(edit.getByRole("checkbox", { name: "db-1" })).toBeFocused()
      await shot("form-withhold-refused")
      await discardForm(page)
      await expect(edit).toBeHidden()

      await page.getByRole("button", { name: "Add destination" }).click()
      const add = page.getByRole("dialog", { name: "Add a backup destination" })
      await add.getByRole("button", { name: "Review change" }).click()
      await expect(add.getByText("Enter the bucket")).toBeVisible()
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
      await expect(page.getByText("Running", { exact: true })).toBeVisible()
      await shot("running")
      await answers({ snapshots: { snapshots: m12.snapshotsRebuilt } })
      await expect(page.getByText("Not confirmed complete")).toHaveCount(2)
      await shot("unconfirmed")
      await answers({ snapshots: { snapshots: [m12.snapshotsShared[0]!, ...m12.snapshotsIncomplete, { ...m12.snapshotsWorst[0]!, otherHost: true, incomplete: true }] } })
      await expect(page.getByText("Other host", { exact: true })).toHaveCount(2)
      await shot("marked")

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

      await answerRead(page, "backups.destination.list", { destinations: m12.destinationsRestored.map((d) => ({ ...d, elsewhere: ["web-1"] })) })
      await answers({ repos: { repos: [{ ...m12.reposDefault[0]!, location: "s3:https://s3.eu-central-1.amazonaws.com/acme-new/darkpanel/web-1" }] } })
      await expect(page.getByText("Not where Darkpanel expects it")).toBeVisible()
      await shot("again-card")
      await page.getByRole("button", { name: "Set up again: Offsite S3" }).click()
      await expect(page.getByLabel("Repository password")).toBeFocused()
      await shot("again")
      await page.route(/\/actions\/backups\.repo\.adopt\/v1\/plan$/, (r) =>
        r.fulfill(json({ type: "about:blank", title: "Invalid input", status: 422, code: "request.invalid_input", detail: "the repository input is invalid", errors: [{ path: "/location", message: m12.locationRefusal }] }, 422)),
      )
      await page.getByLabel("Repository password").fill("pasted-from-the-kit")
      await page.getByRole("dialog").getByRole("button", { name: "Set up again" }).click()
      await expect(page.getByLabel("Location (optional)")).toBeFocused()
      await shot("again-refused")
      await page.getByRole("button", { name: "Cancel" }).click()
      await expect(page.getByRole("dialog")).toBeHidden()
      await answers({ repos: { repos: [{ ...m12.reposDefault[0]!, location: `${m12.destinationsRestored[0]!.location}/old-name` }] } })
      await page.getByRole("button", { name: "About: Under another name" }).click()
      await expect(page.getByText(/set it up again with the location from the recovery kit/).first()).toBeVisible()
      await shot("again-card-name")
      await page.keyboard.press("Escape")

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

    // UI-3, UX-3, UX-4: setting up a repository, and the plan form.
    test(`backups forms ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "backups", state)
      const tab = url(`/hosts/${HOST_ID}/backups`)
      const answers = async (over: { repos?: unknown; plans?: unknown; snapshots?: unknown }) => {
        await answerRead(page, "backups.repo.list", over.repos ?? { repos: m12.reposDefault })
        await answerRead(page, "backups.plan.list", over.plans ?? { plans: m12.plansDefault })
        await answerRead(page, "backups.snapshot.list", over.snapshots ?? { snapshots: m12.snapshotsDefault })
        await page.goto(tab)
      }
      await boot(page, here, true)
      await answers({})

      const answerVolumes = async (volumes: { name: string; containers: string[] }[]) => {
        const containers = volumes.flatMap((v) => v.containers).map((name) => ({ name, state: "running" }))
        await page.route(/\/resources\/docker\/volumes$/, (r) => r.fulfill(json({ volumes })))
        await page.route(/\/resources\/docker\/containers$/, (r) => r.fulfill(json({ containers })))
      }
      const form = async (volumes: { name: string; containers: string[] }[]) => {
        await answerVolumes(volumes)
        await page.goto(tab)
        await page.getByRole("button", { name: "Actions for nightly-files" }).click()
        await page.getByRole("menuitem", { name: "Edit" }).click()
        await expect(page.getByText(/^Next runs:/)).toBeVisible()
      }
      // A dialog taller than the window is shot whole in a tall one.
      const tall = async (state: string) => {
        await page.setViewportSize({ width: vp.width, height: 1500 })
        await shot(state)
        await page.setViewportSize(vp)
      }
      await form([{ name: "shop_uploads", containers: ["shop-web-1", "shop-worker-1"] }])
      await page.getByRole("switch", { name: /shop_uploads/ }).click()
      await expect(page.getByText("Stops shop-web-1 and shop-worker-1 for the read, then starts them again.")).toBeVisible()
      await shot("plan-form")
      await tall("plan-form-whole")
      await page.route(/\/actions\/backups\.schedule\.check\/v1\/read$/, (r) => r.fulfill(json({ type: "about:blank", title: "Invalid input", status: 400, detail: "systemd cannot read this schedule: hour 25 is out of range", code: "request.invalid_input" }, 400)))
      await page.getByLabel("Schedule").fill("*-*-* 25:30")
      await expect(page.getByText("systemd cannot read this schedule: hour 25 is out of range")).toBeVisible()
      await tall("plan-form-invalid")
      await page.getByLabel("Daily").fill("3")
      await expect(page.getByText(/^The next run removes what this no longer keeps/)).toBeVisible()
      await tall("plan-form-fewer")
      await page.unroute(/\/actions\/backups\.schedule\.check\/v1\/read$/)
      await page.unroute(/\/resources\/docker\/volumes$/)
      await answers({ repos: { repos: m12.reposWorst }, plans: { plans: [{ ...m12.plansWorst[0]!, repo: "dst-01" }] } })
      await answerVolumes(Array.from({ length: 100 }, (_, i) => ({ name: `volume-${String(i).padStart(3, "0")}-${"segment".repeat(8)}`, containers: Array.from({ length: 6 }, (_, c) => `tenant-${i}-service-${c}-1`) })))
      await page.getByRole("button", { name: `Actions for ${m12.plansWorst[0]!.slug}` }).click()
      await page.getByRole("menuitem", { name: "Edit" }).click()
      await page.getByRole("checkbox", { name: /^volume-000-segmentsegment/ }).click()
      await page.getByRole("switch", { name: /volume-000-segmentsegment/ }).click()
      await expect(page.getByText(/^Stops tenant-0-service-0-1, .* and tenant-0-service-5-1 for the read/)).toBeVisible()
      const blank = await page.getByRole("dialog").evaluate((el) => {
        el.scrollTop = el.scrollHeight
        return el.getBoundingClientRect().bottom - el.querySelector("form")!.getBoundingClientRect().bottom
      })
      expect(blank, "the form ends where its dialog ends").toBeLessThan(40)
      await page.getByRole("dialog").evaluate((el) => (el.scrollTop = 0))
      await tall("plan-form-worst")

      const steps = (error: object | null) => ({ steps: [{ id: "attach", ordinal: 2, host: HOST_ID, action: "backups.repo.attach/v1", state: "applying", attempt: 1, childChangeId: "change-child", earlierChildChangeIds: null, childDeadline: null, error }] })
      const change = { id: "change-setup", hostId: null, action: "backups.repo.init", version: 1, class: "composite", state: "completed", actor: "user:admin", createdAt: m12.m12Now, updatedAt: m12.m12Now, revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null }
      const refused = { code: "core.child_failed", message: "step attach failed" }
      let n = 0
      let code: string | null = null
      let output: { status: number; body: unknown } = { status: 200, body: { value: m12.recoveryKitUnchanged } }
      await page.route(/\/actions\/backups\.repo\.(init|adopt)\/v1\/plan$/, (r) => r.fulfill(json({ planId: "plan-setup", hostId: null, action: /actions\/([^/]+)/.exec(r.request().url())![1], version: 1, inputHash: "sha256:fixture", diff: [{ op: "+", text: `repository ${m12.reposDefault[0]!.location} at Offsite S3` }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null })))
      const ended = () => (code === null ? { ...change, id: `change-setup-${n}` } : { ...change, id: `change-setup-${n}`, state: "failed", error: refused })
      await page.route(/\/actions\/backups\.repo\.init\/v1\/apply$/, (r) => {
        n++
        return r.fulfill(json(ended()))
      })
      await page.route(/\/api\/v1\/changes\/change-setup-\d+$/, (r) => r.fulfill(json(ended())))
      await page.route(/\/api\/v1\/changes\/change-setup-\d+\/steps$/, (r) => r.fulfill(json(steps(code === null ? null : refused))))
      await page.route(/\/api\/v1\/changes\/change-child$/, (r) => r.fulfill(json({ ...change, id: "change-child", class: "compensable", state: "failed", error: { code, message: code === "not_found" ? "there is no repository named web-1 at Offsite S3" : "refused" } })))
      await page.route(/\/api\/v1\/changes\/change-setup-\d+\/output$/, (r) => r.fulfill(json(output.body, output.status)))
      const apply = async () => {
        await expect(page.getByRole("button", { name: "Apply" })).toBeEnabled()
        await page.getByRole("button", { name: "Apply" }).click()
      }
      // The controller holds the password of a repository web-1 lacks, or knows of none.
      const setup = async (held = false) => {
        await answerRead(page, "backups.destination.list", { destinations: m12.destinationsDefault.map((d) => ({ ...d, hosts: held ? ["web-1"] : [], outOfDate: [] })) })
        await answers({ repos: { repos: [] }, plans: { plans: [] } })
        await page.getByRole("button", { name: "Set up a repository" }).click()
        await expect(page.getByRole("combobox", { name: "Destination" })).toBeVisible()
      }
      await setup(true)
      await expect(page.getByText("The setup uses its place and password.")).toBeVisible()
      await shot("setup-held")
      await setup()
      await shot("setup")
      code = "backups.repo_exists"
      await page.getByRole("button", { name: "Review change" }).click()
      await apply()
      await expect(page.getByText("A repository already exists there")).toBeVisible()
      await shot("setup-exists")
      await page.getByRole("button", { name: "Use the existing repository" }).click()
      code = "backups.wrong_password"
      await apply()
      await expect(page.getByLabel("Repository password")).toBeVisible()
      await page.getByRole("button", { name: "Use the existing repository" }).click()
      await expect(page.getByText("Paste the password from the recovery kit")).toBeVisible()
      await shot("setup-password")
      code = "backups.repo_exists"
      await setup()
      await page.getByRole("button", { name: "Review change" }).click()
      await apply()
      await page.getByRole("button", { name: "Use the existing repository" }).click()
      code = "not_found"
      await apply()
      await expect(page.getByLabel("Location (optional)")).toBeFocused()
      await shot("setup-location")
      code = null
      for (const [state, text] of [["kit-unchanged", "The password is unchanged; Reveal shows it (step-up)."], ["kit-taken", "This kit was already shown. Reveal shows it again."]] as const) {
        await setup()
        await page.getByRole("button", { name: "Review change" }).click()
        await apply()
        await expect(page.getByText(text)).toBeVisible()
        await shot(state)
        output = { status: 404, body: { type: "about:blank", title: "Not found", status: 404, detail: "no change", code: "change.not_found" } }
      }
    })

    // UI-4, UX-5: the restore dialog in every state, and the restored copies.
    test(`restore ${vp.width} ${theme}`, async ({ page }) => {
      const { answer, open, review, apply, shot, tall } = await restoring(page, here, "restore", 1200)
      const paths = page.getByLabel("Paths to restore")
      const name = page.getByLabel(/^New database name/)

      await open("a81d33e0")
      await paths.fill("/srv/www/shop/config")
      await tall("copy")
      await paths.fill("srv/www")
      await review()
      await expect(page.getByText("Use absolute paths, one on each line")).toBeVisible()
      await tall("copy-invalid")
      await open("a81d33e0", "Restore in place")
      await paths.fill("/srv/www/shop/config")
      await shot("files")
      await tall("files-whole")
      await paths.fill(Array.from({ length: 100 }, (_, i) => `/srv/${"tenant-".repeat(18)}${i}`).join("\n"))
      await expect(page.getByText("and 95 more")).toBeVisible()
      await tall("files-worst")
      await open("c02e9f17", "Restore in place")
      await tall("volume")
      await open("c02e9f17", "Restore in place", [{ ...m12.snapshotsIncomplete[1]!, otherHost: true }])
      await tall("volume-incomplete")
      await open("c02e9f17", "Restore in place")
      await review()
      await expect(page.getByLabel("Type nightly-files to confirm")).toBeVisible()
      await tall("review")
      await open("4f9c2a1b", "Restore in place")
      await tall("database")
      await open("4f9c2a1b", "Restore into a new database")
      await name.fill("shop_restored")
      await tall("database-new")
      answer.refusal = { type: "about:blank", title: "Invalid input", status: 400, detail: "instance shop-db already has a database shop; choose a name no database has", code: "request.invalid_input", errors: [{ path: "/newName", message: "instance shop-db already has a database shop; choose a name no database has" }] }
      await open("4f9c2a1b", "Restore into a new database", m12.snapshotsRebuilt)
      await name.fill("shop")
      await review()
      await expect(page.getByText(/already has a database shop/)).toBeVisible()
      await tall("unconfirmed")
      answer.refusal = null
      const worst = { ...m12.snapshotsWorst[2]!, id: "0badc0de0001", unconfirmed: true }
      await open("0badc0de", "Restore into a new database", [worst])
      await name.fill("t".repeat(63))
      await tall("unconfirmed-worst")
      await open("7d20b6ce", undefined, m12.snapshotsRebuilt)
      await tall("globals-unconfirmed")
      await open("7d20b6ce", "Restore in place", [{ ...m12.snapshotsRebuilt[2]!, unconfirmed: undefined }])
      await tall("globals")

      await open("a81d33e0")
      await apply()
      await expect(page.getByRole("dialog", { name: "Restoring a copy" })).toBeVisible()
      await shot("running")
      answer.ended = { state: "failed", error: { code: m12.restoreNoSpace.code, message: m12.restoreNoSpace.detail } }
      await open("a81d33e0")
      await apply()
      await expect(page.getByText("Not enough space")).toBeVisible()
      await shot("no-space")
      answer.ended = { state: "completed", output: { ...m12.restoreCopyResult, path: `${m12.restoreCopyResult.path}/shop-db/${"tenant".repeat(9)}.pgdump` } }
      await open("a81d33e0")
      await apply()
      await expect(page.getByRole("dialog", { name: "Restored a copy" })).toBeVisible()
      await shot("finished-copy")
      answer.ended = { state: "completed", output: m12.restoreInplaceResult }
      await open("a81d33e0", "Restore in place")
      await apply()
      await expect(page.getByRole("dialog", { name: "Restored in place" })).toBeVisible()
      await shot("finished-in-place")
      answer.ended = { state: "completed", output: m12.restoreNewDatabaseResult }
      await open("4f9c2a1b", "Restore into a new database")
      await name.fill("shop_restored")
      await apply()
      await expect(page.getByRole("dialog", { name: "Restored into a new database" })).toBeVisible()
      await shot("finished-new-database")

      await page.goto(url(`/hosts/${HOST_ID}/backups`))
      await page.getByRole("button", { name: `Delete the restored copy ${m12.restoreCopyResult.id}` }).click()
      await expect(page.getByLabel(`Type ${m12.restoreCopyResult.id} to confirm`)).toBeVisible()
      await shot("delete-copy")
      for (const [state, output, text] of [["copies-loading", "hang", "Loading the restored copies"], ["copies-error", "error", "Couldn't load the restored copies: The controller is busy; try again"], ["copies-none", { restores: [] }, "No restored copies. Restore on a snapshot makes one."], ["copies-worst", { restores: m12.restoresWorst }, "Whole snapshot"]] as const) {
        await answerRead(page, "backups.restore.list", output)
        await page.goto(url(`/hosts/${HOST_ID}/backups`))
        await expect((state === "copies-loading" ? page.getByLabel(text) : page.getByText(text)).first()).toBeVisible()
        await shot(state)
      }
    })

    // The restore of a PostgreSQL database: what of its dump is refused, and the
    // choice of superuser rights.
    test(`restore database ${vp.width} ${theme}`, async ({ page }) => {
      const { answer, open, review, shot, tall } = await restoring(page, here, "restore-db", 1800)
      const form = page.getByRole("dialog", { name: "Restore a snapshot" })
      const box = page.getByRole("checkbox", { name: "Restore with superuser rights" })
      const inPlace = (snapshots?: unknown) => open("4f9c2a1b", "Restore in place", snapshots)

      answer.refusal = "hang"
      await inPlace()
      await review()
      await expect(page.getByText("Reading the snapshot. This can take a minute or two.")).toBeVisible()
      await tall("reading")

      answer.refusal = m12.restoreRefusals.superuser
      await inPlace()
      await review()
      await expect(box).toBeVisible()
      await expect(form.getByText("This dump needs superuser rights"), "what was refused is in sight").toBeInViewport({ ratio: 1 })
      await shot("superuser-window")
      await tall("superuser")
      await box.click()
      await tall("superuser-ticked")
      answer.refusal = m12.restoreRefusals.users
      await review()
      await expect(form.getByText(m12.restoreRefusals.users.detail)).toBeVisible()
      await tall("superuser-and-users")
      answer.refusal = m12.restoreRefusals.superuser
      await form.getByRole("radio", { name: "Restore into a new database" }).click()
      await page.getByLabel(/^New database name/).fill("shop_copy")
      await review()
      await expect(box).toBeVisible()
      await tall("superuser-new-database")
      answer.refusal = m12.restoreRefusals.superuserWorst
      await open("0badc0de", "Restore in place", [{ ...m12.snapshotsWorst[2]!, id: "0badc0de0001" }])
      await review()
      await expect(form.getByText("may not load 332 of its objects.")).toBeVisible()
      expect(await form.evaluate((el) => el.scrollWidth <= el.clientWidth), "the dialog does not scroll sideways").toBe(true)
      await shot("superuser-worst-window")
      await tall("superuser-worst")
      await inPlace(m12.snapshotsRefused)
      await expect(form.getByText("The last restore needed superuser rights")).toBeVisible()
      await tall("superuser-before")

      for (const [state, refusal] of [["users", m12.restoreRefusals.users], ["newer-release", m12.restoreRefusals.newerRelease]] as const) {
        answer.refusal = refusal
        await inPlace()
        await review()
        await expect(form.getByText(refusal.detail)).toBeVisible()
        await tall(`refused-${state}`)
      }
    })

    // The load of a dump: what the review says of it, and how it ends.
    test(`restore load ${vp.width} ${theme}`, async ({ page }) => {
      const { answer, open, review, apply, shot, tall } = await restoring(page, here, "restore-db", 1800)
      const inPlace = () => open("4f9c2a1b", "Restore in place")

      for (const [state, diff] of [["in-place", m12.restorePlans.inPlace], ["new-database", m12.restorePlans.newDatabase], ["superuser", m12.restorePlans.superuser], ["worst", m12.restorePlans.worst]] as const) {
        answer.diff = diff
        await open("4f9c2a1b", state === "new-database" ? "Restore into a new database" : "Restore in place")
        if (state === "new-database") await page.getByLabel(/^New database name/).fill("shop_copy")
        await review()
        await expect(page.getByLabel("Planned changes")).toContainText(diff[0]!.text)
        await tall(`review-${state}`)
      }

      for (const [state, error] of Object.entries(m12.restoreFailures)) {
        answer.ended = { state: "failed", error }
        await inPlace()
        await apply()
        await expect(page.getByText(error.message)).toBeVisible()
        await tall(`failed-${state.replace(/[A-Z]/g, (c) => `-${c.toLowerCase()}`)}`)
      }
      answer.ended = { state: "completed", output: m12.restoreEmptyViewsResult }
      await inPlace()
      await apply()
      await expect(page.getByText(/^These materialized views are empty/)).toBeVisible()
      await shot("finished-empty-views")

      for (const [state, error] of [["", m12.restoreFailures.superuser], ["-worst", m12.restoreFailures.worst]] as const) {
        answer.ended = {}
        await inPlace()
        await apply()
        await expect(page.getByRole("dialog", { name: "Restoring in place" })).toBeVisible()
        await page.keyboard.press("Escape")
        await expect(page.getByRole("dialog")).toBeHidden()
        answer.ended = { state: "failed", error }
        await expect(page.locator(".dr-toast-title")).toHaveText("The restore failed")
        await settle(page)
        await expect(page.locator(".dr-toast"), "the whole toast is in sight").toBeInViewport({ ratio: 1 })
        await page.screenshot({ path: `${EVIDENCE}/restore-db-failed-toast${state}-${vp.width}-${theme}.png` })
      }
    })

    // UI-5, UX-10: the Databases tab and the sheet of an instance.
    test(`databases ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "databases", state)
      // A dialog or sheet taller than the window is shot whole in a tall one.
      const tall = async (state: string) => {
        await page.setViewportSize({ width: vp.width, height: 1500 })
        await shot(state)
        await page.setViewportSize(vp)
      }
      const tab = async (list: unknown = m12.instancesDefault) => {
        await answerRead(page, "databases.instance.list", list)
        await page.goto(url(`/hosts/${HOST_ID}/databases`))
      }
      const stopped = { ...m12.instancesDefault, instances: m12.instancesUnhealthy }
      await boot(page, here, true)

      await tab("hang")
      await expect(page.getByLabel("Loading the database instances")).toBeVisible()
      await shot("loading")
      await tab("error")
      await expect(page.getByRole("button", { name: "Retry" })).toBeVisible()
      await shot("error")
      await tab({ ...m12.instancesDefault, instances: [], keptVolumes: [] })
      await expect(page.getByText("No database instances yet")).toBeVisible()
      await shot("empty")
      await tab(m12.instancesWorst)
      await expect(page.getByText("No container").first()).toBeVisible()
      if (vp.width === 1440) await expect(page.getByRole("button", { name: `Actions for ${m12.instancesWorst.instances[0]!.name}` }), "the row menu needs no sideways scroll").toBeInViewport({ ratio: 1 })
      await shot("worst")
      await tab(stopped)
      await expect(page.getByText("Unhealthy")).toBeVisible()
      await shot("unhealthy")
      await page.getByRole("button", { name: "analytics", exact: true }).click()
      await expect(page.getByText("The instance is not running. Start it to see its databases and users.")).toBeVisible()
      await shot("sheet-stopped")

      const sheet = async (output: unknown = m12.instanceDetail) => {
        await answerRead(page, "databases.instance.get", output)
        await tab()
        await page.getByRole("button", { name: "shop-db", exact: true }).click()
      }
      await sheet("hang")
      await expect(page.getByLabel("Loading the databases and users")).toBeVisible()
      await shot("sheet-loading")
      await sheet("error")
      await expect(page.getByRole("dialog").getByRole("button", { name: "Retry" })).toBeVisible()
      await shot("sheet-error")
      await sheet(m12.instanceDetailWorst)
      await expect(page.getByText("No access")).toBeAttached()
      expect(await page.getByRole("dialog").evaluate((el) => el.scrollWidth <= el.clientWidth), "the sheet does not scroll sideways").toBe(true)
      await tall("sheet-worst")
      await sheet(m12.instanceDetailMarked)
      await expect(page.getByText("Temporary, made by a restore")).toBeAttached()
      await tall("sheet-marked-users")
      await sheet()
      await expect(page.getByRole("table", { name: "Users" })).toBeVisible()
      await shot("sheet")
      await tall("sheet-whole")
      await page.getByRole("button", { name: "Add database", exact: true }).click()
      await page.getByLabel("Name").fill("shop")
      await expect(page.getByText("shop already exists")).toBeVisible()
      await shot("add-database")
      await discardForm(page)
      await page.getByRole("button", { name: "Add user" }).click()
      await page.getByLabel("Name").fill("billing")
      await shot("add-user")
    })

    // UX-6: the forms of the Databases tab, its passwords and a removal.
    test(`databases forms ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "databases", state)
      const tall = async (state: string) => {
        await page.setViewportSize({ width: vp.width, height: 1500 })
        await shot(state)
        await page.setViewportSize(vp)
      }
      const tab = () => page.goto(url(`/hosts/${HOST_ID}/databases`))
      await boot(page, here, true)

      const change = { id: "change-db", hostId: HOST_ID, action: "databases.instance.create", version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: m12.m12Now, updatedAt: m12.m12Now, revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null }
      let output: { status: number; body: unknown } = { status: 200, body: { value: m12.instanceCreated } }
      await page.route(/\/actions\/databases\.[^/]+\/v1\/plan$/, (r) => {
        const action = /actions\/([^/]+)/.exec(r.request().url())![1]!
        const { input } = r.request().postDataJSON() as { input: { name: string } }
        const diff = [
          { op: "-", text: "container darkpanel-db-analytics (mysql 8.4)" },
          { op: "-", text: "volume darkpanel-db-analytics-data and every database in it; this change cannot be undone" },
          { op: " ", text: "last successful dump: never backed up" },
        ]
        const remove = action === "databases.instance.remove"
        return r.fulfill(json({ planId: "plan-db", hostId: HOST_ID, action, version: 1, inputHash: "sha256:fixture", diff: remove ? diff : [{ op: "+", text: "container darkpanel-db-app from postgres:19 on network darkpanel-data" }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: remove ? input.name : null }))
      })
      await page.route(/\/actions\/databases\.[^/]+\/v1\/apply$/, (r) => r.fulfill(json(change)))
      await page.route(/\/api\/v1\/changes\/change-db$/, (r) => r.fulfill(json(change)))
      await page.route(/\/api\/v1\/changes\/change-db\/output$/, (r) => r.fulfill(json(output.body, output.status)))
      const create = async (name: string, port: string) => {
        await tab()
        await page.getByRole("button", { name: "Add database instance" }).click()
        await page.getByLabel("Name").fill(name)
        await page.getByLabel("First database").fill("shop")
        await page.getByLabel("Its owner").fill("shop")
        await page.getByLabel("Loopback port (optional)").fill(port)
        await page.getByLabel("Memory limit in MiB (optional)").fill("1024")
      }
      await create("Shop_DB", "15432")
      await expect(page.getByText("shop-db already uses port 15432")).toBeVisible()
      await tall("form-invalid")
      for (const [state, answer, text] of [
        ["password", { status: 200, body: { value: m12.instanceCreated } }, "This is the only time Darkpanel shows this password. Copy it now."],
        ["password-shown", { status: 404, body: { type: "about:blank", title: "Not found", status: 404, detail: "no change", code: "change.not_found" } }, "This password was already shown. Reset the password to get a new one."],
        ["password-error", { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "The controller is busy; try again", code: "unavailable" } }, "Couldn't read the password: The controller is busy; try again"],
      ] as const) {
        output = answer
        await create("app", "15433")
        if (state === "password") await tall("form")
        await page.getByRole("button", { name: "Review change" }).click()
        await expect(page.getByRole("button", { name: "Apply" })).toBeEnabled()
        if (state === "password") await shot("review")
        await page.getByRole("button", { name: "Apply" }).click()
        await expect(page.getByText(text)).toBeVisible()
        await shot(state)
      }

      await page.route(/\/actions\/databases\.superuser\.reveal\/v1\/reveal$/, (r) => r.fulfill(json({ value: m12.superuserPassword })))
      await tab()
      await page.getByRole("button", { name: "shop-db", exact: true }).click()
      await page.getByRole("button", { name: "Reveal superuser password" }).click()
      await expect(page.getByRole("dialog", { name: "Superuser password of shop-db" })).toBeVisible()
      await shot("superuser")

      const menu = async (of: string, item: string) => {
        await page.getByRole("button", { name: `Actions for ${of}` }).click()
        await page.getByRole("menuitem", { name: item, exact: true }).click()
      }
      await tab()
      await page.getByRole("button", { name: "Actions for shop-db" }).click()
      await expect(page.getByRole("menuitem", { name: "Automatic updates" })).toBeVisible()
      await shot("menu")
      await page.keyboard.press("Escape")
      await expect(page.getByRole("table", { name: "Kept data volumes" })).toBeVisible()
      await shot("default")
      await menu("shop-db", "Automatic updates")
      await shot("updates")
      await page.getByLabel("To", { exact: true }).fill("03:30")
      await expect(page.getByText("The window is at least 1 hour long")).toBeVisible()
      await shot("updates-short")
      await tab()
      await menu("analytics", "Remove")
      await shot("remove")
      await page.getByRole("checkbox", { name: "Also delete the data volume" }).click()
      await expect(page.getByText("The databases cannot be restored")).toBeVisible()
      await shot("remove-data")
      await page.getByRole("button", { name: "Review change" }).click()
      await expect(page.getByLabel("Type analytics to confirm")).toBeVisible()
      await shot("remove-review")
    })

    // UX-1, UX-9: the Databases tab of a viewer and an operator, and of a host
    // without Docker.
    test(`databases roles ${vp.width} ${theme}`, async ({ page }) => {
      for (const scope of ["read", "operate"] as const) {
        await page.unrouteAll({ behavior: "ignoreErrors" })
        await boot(page, here, scope)
        await page.goto(url(`/hosts/${HOST_ID}/databases`))
        await expect(page.getByRole("table", { name: "Database instances" })).toBeVisible()
        await expect(page.getByRole("button", { name: /^Actions for/ })).toHaveCount(scope === "read" ? 0 : 2)
        await expect(page.getByRole("button", { name: /^(Add|Delete)/ })).toHaveCount(0)
        await snap(page, here, "databases", scope === "read" ? "viewer" : "operator")
      }
      await page.getByRole("button", { name: "shop-db", exact: true }).click()
      await expect(page.getByRole("table", { name: "Users" })).toBeVisible()
      await expect(page.getByRole("button", { name: /^(Add|Drop|Reset|Reveal)/ })).toHaveCount(0)
      await snap(page, here, "databases", "sheet-operator")
      await page.unrouteAll({ behavior: "ignoreErrors" })
      await boot(page, here, true, (h) => ({ ...h, modules: h.modules.map((m) => (m.id === "databases" ? { ...m, available: false, reason: "Install Docker to use databases: the Docker Engine does not answer" } : m)) }))
      await page.goto(url(`/hosts/${HOST_ID}/databases`))
      await expect(page.getByRole("heading", { name: "Install Docker to use databases" })).toBeVisible()
      await snap(page, here, "databases", "docker-missing")
    })

    // UI-6, UX-10: the Stacks tab.
    test(`stacks ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "stacks", state)
      const tab = async (list: m12.M12Stack[] | "hang" | "error" = m12.stacksDefault) => {
        await answerRead(page, "stacks.stack.list", typeof list === "string" ? list : { stacks: list })
        await page.goto(url(`/hosts/${HOST_ID}/stacks`))
      }
      await boot(page, here, true)

      await tab("hang")
      await expect(page.getByLabel("Loading the stacks")).toBeVisible()
      await shot("loading")
      await tab("error")
      await expect(page.getByRole("button", { name: "Retry" })).toBeVisible()
      await shot("error")
      await tab([])
      await expect(page.getByText("No stacks yet")).toBeVisible()
      await shot("empty")
      await tab()
      await expect(page.getByText("3 behind")).toBeVisible()
      await shot("default")
      await page.route(/\/actions\/stacks\.stack\.fetch\/v1\/read$/, () => undefined)
      await page.getByRole("button", { name: "Actions for monitoring" }).click()
      await page.getByRole("menuitem", { name: "Check now" }).click()
      await expect(page.getByText("Checking")).toBeVisible()
      await shot("checking")
      await tab(stackStates)
      await expect(page.getByText("Branch moved back")).toBeVisible()
      await shot("states")
      await tab(m12.stacksWorst)
      await expect(page.getByText("50+ behind")).toBeVisible()
      if (vp.width === 1440) await expect(page.getByRole("button", { name: `Actions for ${m12.stacksWorst[0]!.name}` }), "the row menu needs no sideways scroll").toBeInViewport({ ratio: 1 })
      await shot("worst")
    })

    // UI-6: the sheet of a stack.
    test(`stacks sheet ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "stacks", state)
      // A sheet taller than the window is shot whole in a tall one.
      const tall = async (state: string) => {
        await page.setViewportSize({ width: vp.width, height: 1600 })
        await shot(state)
        await page.setViewportSize(vp)
      }
      const sheet = async (output: unknown = m12.stackDetail) => {
        await answerRead(page, "stacks.stack.get", output)
        await page.goto(url(`/hosts/${HOST_ID}/stacks`))
        await page.getByRole("button", { name: "shop", exact: true }).click()
      }
      await boot(page, here, true)
      await answerRead(page, "stacks.stack.list", { stacks: m12.stacksBehind })

      await sheet("hang")
      await expect(page.getByLabel("Loading the stack")).toBeVisible()
      await shot("sheet-loading")
      await sheet("error")
      await expect(page.getByRole("dialog").getByRole("button", { name: "Retry" })).toBeVisible()
      await shot("sheet-error")
      await sheet(m12.stackDetailWorst)
      await expect(page.getByText("Commits behind: 50+ behind")).toBeVisible()
      expect(await page.getByRole("dialog").evaluate((el) => el.scrollWidth <= el.clientWidth), "the sheet does not scroll sideways").toBe(true)
      await tall("sheet-worst")
      await sheet({ ...m12.stackDetail, deployed: "", head: "", behind: null, running: 0, containers: 0, fetchResult: "auth_failed", hostKey: "Host key trusted on first use", hostKeyFingerprint: undefined, commits: [], deploys: [], envNames: [], auto: null })
      await expect(page.getByText("Known after the first fetch")).toBeVisible()
      await tall("sheet-new")
      await sheet({ ...m12.stackDetail, trusted: true, auto: { ...m12.stackDetail.auto!, result: "started" } })
      await expect(page.getByText(`Auto-deploy of ${short(m12.stackDetail.head)} is running`)).toBeVisible()
      await shot("sheet-deploying")
      await page.route(/\/actions\/stacks\.stack\.fetch\/v1\/read$/, () => undefined)
      await sheet()
      await expect(page.getByRole("table", { name: "Deploy history" })).toBeVisible()
      await shot("sheet")
      await tall("sheet-whole")
      await page.getByRole("button", { name: "Check now" }).click()
      await expect(page.getByRole("button", { name: "Check now" })).toHaveAttribute("aria-busy", "true")
      await shot("sheet-checking")
    })

    // UX-7: a deploy and how it ends or is refused, trust, an edit and a
    // removal.
    test(`stacks forms ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "stacks", state)
      const tall = async (state: string) => {
        await page.setViewportSize({ width: vp.width, height: 1500 })
        await shot(state)
        await page.setViewportSize(vp)
      }
      const list = [m12.stacksBehind[0]!, ...m12.stacksDefault.slice(1)]
      let commits = m12.stackDetail.commits
      let refused = false
      let elevated = false
      let state = "applying"
      const keptLog = [
        "The end of the log of container shop-api-1, which is gone with it: ",
        "2026-12-12T09:14:02Z INFO starting api 2.4.0 with 4 workers",
        `2026-12-12T09:14:03Z ERROR connect to postgres://api@db.internal.example.com:5432/shop?sslmode=require&application_name=${"shop-api-".repeat(8)}: connection refused`,
        ...Array.from({ length: 17 }, (_, i) => `2026-12-12T09:14:${String(i + 4).padStart(2, "0")}Z WARN the database does not answer, attempt ${i + 1} of 17, next one in 5 seconds`),
        "healthcheck, exit status 1: curl: (7) Failed to connect to localhost port 8080 after 0 ms: Could not connect to server",
      ].join("\n")
      const change = () => ({ id: "change-st", hostId: HOST_ID, action: "stacks.stack.deploy", version: 1, class: "compensable", state, actor: "user:admin", createdAt: m12.m12Now, updatedAt: m12.m12Now, revertDeadline: null, output: null, error: state === "failed" ? { code: "unavailable", message: `after 2 minutes, service api of project shop is unhealthy, not healthy; commit ${short(m12.stackDetail.deployed)} and the images the services ran were put back\n${keptLog}` } : null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null })
      const diffs: Record<string, { op: string; text: string }[]> = {
        "stacks.stack.trust": [
          { op: "+", text: "stack shop is trusted with root: the untrusted stack policy is not checked for it" },
          { op: " ", text: "its deploys, updates, rollbacks and undos run its Compose files as they are, so its containers can hold root on this host" },
          { op: " ", text: "a new repository, branch, subdirectory or Compose file list clears the trust; an undo checks the policy again" },
        ],
        "stacks.stack.delete": [
          { op: "-", text: "stack shop from git@github.com:acme/shop-deploy.git: its record, its deploy key and its stored secrets" },
          { op: "-", text: "3 containers of project shop, stopped and removed with the project's networks" },
          { op: "-", text: "volume shop_uploads and everything in it; this change cannot be undone" },
          { op: " ", text: "last successful backup of volume shop_uploads: never backed up" },
          { op: "-", text: "/var/lib/darkpanel-data/stacks/shop/data and everything in it; this change cannot be undone" },
          { op: " ", text: "last successful backup of /var/lib/darkpanel-data/stacks/shop/data: 2026-12-12 02:31 UTC; what it holds can be restored on the Backups tab while its snapshot is kept" },
          { op: "-", text: "/var/lib/darkpanel-data/stacks/shop/repo cannot be restored from git alone: a container or somebody on the host wrote in it: cache/, state.json" },
          { op: " ", text: "last successful backup of /var/lib/darkpanel-data/stacks/shop/repo: never backed up" },
        ],
      }
      await boot(page, here, true)
      await answerRead(page, "stacks.stack.list", { stacks: list })
      await page.unroute(/\/api\/v1\/events$/)
      await page.route(/\/api\/v1\/events$/, (r) => r.fulfill({ status: 200, contentType: "text/event-stream", body: `retry: 200\nevent: change\ndata: ${JSON.stringify({ changeId: "change-st", action: "stacks.stack.deploy", state: "completed" })}\n\n` }))
      await page.route(/\/actions\/stacks\.[^/]+\/v1\/plan$/, (r) => {
        const action = /actions\/([^/]+)/.exec(r.request().url())![1]!
        if (action === "stacks.stack.trust" && !elevated) return r.fulfill(json({ type: "about:blank", title: "Step-up required", status: 403, detail: "Enter a fresh authenticator code", code: "auth.step_up_required" }, 403))
        if (refused) return r.fulfill(json({ type: "about:blank", title: "Refused", status: 422, detail: "the untrusted stack policy refuses compose.yaml", ...m12.restrictedRefusal }, 422))
        return r.fulfill(json({ planId: "plan-st", hostId: HOST_ID, action, version: 1, inputHash: "sha256:fixture", diff: diffs[action] ?? deployPlan(commits), guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: action === "stacks.stack.delete" ? "shop" : null }))
      })
      await page.route(/\/actions\/stacks\.[^/]+\/v1\/apply$/, (r) => r.fulfill(json(change(), 202)))
      await page.route(/\/api\/v1\/changes\/change-st$/, (r) => r.fulfill(json(change())))
      await page.route(/\/api\/v1\/auth\/step-up$/, (r) => {
        elevated = true
        return r.fulfill(json({ elevatedUntil: "2099-01-01T00:00:00Z" }))
      })
      const tab = () => page.goto(url(`/hosts/${HOST_ID}/stacks`))
      const menu = async (of: string, item: string) => {
        await page.getByRole("button", { name: `Actions for ${of}` }).click()
        await page.getByRole("menuitem", { name: item, exact: true }).click()
      }

      await tab()
      await page.getByRole("button", { name: "Actions for shop" }).click()
      await expect(page.getByRole("menuitem", { name: "Trust" })).toBeVisible()
      await shot("menu")
      await page.keyboard.press("Escape")
      await menu("shop", "Deploy")
      await expect(page.getByRole("button", { name: "Apply" })).toBeEnabled()
      await shot("deploy")
      await page.getByRole("button", { name: "Apply" }).click()
      await expect(page.getByText("Deploying: waits up to 2 min for health")).toBeVisible()
      await shot("deploy-runs")
      state = "failed"
      await expect(page.getByRole("dialog").getByRole("alert")).toContainText("The end of the log of container shop-api-1")
      await shot("deploy-failed")
      commits = m12.stackDetailWorst.commits
      await tab()
      await menu("shop", "Deploy")
      await expect(page.getByRole("button", { name: "Apply" })).toBeEnabled()
      await shot("deploy-worst")
      await page.getByRole("button", { name: "Apply" }).scrollIntoViewIfNeeded()
      await shot("deploy-worst-end")
      refused = true
      await tab()
      await menu("shop", "Deploy")
      await expect(page.getByRole("table", { name: "Refused keys" })).toBeVisible()
      await shot("refused")
      refused = false

      await tab()
      await menu("shop", "Trust")
      await expect(page.getByText("Trust asks for your authenticator code first.")).toBeVisible()
      await shot("trust")
      await page.getByRole("button", { name: "Review change" }).click()
      await page.getByLabel("Authenticator code", { exact: true }).fill("123456")
      await page.keyboard.press("Enter")
      await expect(page.getByRole("button", { name: "Apply" })).toBeEnabled()
      await shot("trust-review")

      await tab()
      await menu("traefik", "Edit")
      await page.getByLabel("Repository").fill("git@github.com:acme/edge-next.git")
      await expect(page.getByText("A new repository clears the stack's trust")).toBeVisible()
      await tall("edit")
      await page.getByLabel("Check every (minutes)").fill("3")
      await page.getByLabel("Wait for health (minutes)").fill("")
      await page.getByRole("button", { name: "Review change" }).click()
      await expect(page.getByText("Use 1 to 30")).toBeVisible()
      await tall("edit-invalid")

      await tab()
      await menu("shop", "Delete")
      await shot("delete")
      await page.getByRole("checkbox", { name: "Also delete the volumes" }).click()
      await page.getByRole("checkbox", { name: "Also delete the stack's data" }).click()
      await expect(page.getByText("Deleting the volumes and the data cannot be undone")).toBeVisible()
      await shot("delete-data")
      await page.getByRole("button", { name: "Review change" }).click()
      await expect(page.getByLabel("Type shop to confirm")).toBeVisible()
      await shot("delete-review")
    })

    // UX-7: a stack added step by step, its secrets and its key.
    test(`stacks add ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "stacks", state)
      const tall = async (state: string) => {
        await page.setViewportSize({ width: vp.width, height: 1500 })
        await shot(state)
        await page.setViewportSize(vp)
      }
      let result = "auth_failed"
      let detail: Partial<typeof m12.stackDetail> = { ...m12.stackDetail, name: "blog", deployed: "", head: "", behind: null, hostKey: "Host key trusted on first use", hostKeyFingerprint: undefined, commits: [], deploys: [], envNames: [], auto: null }
      const press = (name: string) => page.getByRole("dialog").last().getByRole("button", { name, exact: true }).click()
      const apply = async () => {
        await expect(page.getByRole("button", { name: "Apply" })).toBeEnabled()
        await press("Apply")
      }
      const add = async (repository: string) => {
        await page.goto(url(`/hosts/${HOST_ID}/stacks`))
        await page.getByRole("button", { name: "Add stack" }).click()
        await page.getByLabel("Name", { exact: true }).fill("blog")
        await page.getByLabel("Repository").fill(repository)
      }
      const secrets = async (repository: string, signIn?: string) => {
        await add(repository)
        if (signIn !== undefined) {
          await page.getByLabel("Sign-in").click()
          await page.getByRole("option", { name: signIn }).click()
        }
        await press("Review change")
        await apply()
        await expect(page.getByRole("dialog", { name: "Stack secrets" })).toBeVisible()
      }
      const change = (action: string) => ({ id: `change-${action}`, hostId: HOST_ID, action, version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: m12.m12Now, updatedAt: m12.m12Now, revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null })
      await boot(page, here, true)
      await page.route(/\/actions\/stacks\.stack\.get\/v1\/read$/, (r) => r.fulfill(json({ output: detail })))
      await page.route(/\/actions\/stacks\.stack\.fetch\/v1\/read$/, (r) => (result === "hang" ? undefined : r.fulfill(json({ output: { name: "blog", deployed: "", head: "", commits: [], fetchedAt: m12.m12Now, result } }))))
      await page.route(/\/actions\/stacks\.[^/]+\/v1\/plan$/, (r) => {
        const action = /actions\/([^/]+)/.exec(r.request().url())![1]!
        return r.fulfill(json({ planId: "plan-add", hostId: HOST_ID, action, version: 1, inputHash: "sha256:fixture", diff: [{ op: "+", text: action }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null }))
      })
      await page.route(/\/actions\/stacks\.[^/]+\/v1\/apply$/, (r) => r.fulfill(json(change(/actions\/([^/]+)/.exec(r.request().url())![1]!), 202)))
      await page.route(/\/api\/v1\/changes\/change-stacks\.[^/]+$/, (r) => r.fulfill(json(change(/change-(.*)$/.exec(r.request().url())![1]!))))

      await add("git@github.com:acme/blog-deploy.git")
      await tall("add")
      await page.getByLabel("Name", { exact: true }).fill("Blog")
      for (const label of ["Repository", "Branch", "Compose files, one a line", "Check every (minutes)"]) await page.getByLabel(label).fill("")
      await page.getByRole("switch").click()
      await press("Review change")
      await expect(page.getByText("Enter a repository")).toBeVisible()
      await tall("add-invalid")

      await secrets("git@github.com:acme/blog-deploy.git")
      await page.getByLabel("Variable 1 name").fill("DATABASE_URL")
      await page.getByLabel("Variable 1 value").fill("postgresql://blog")
      await shot("add-secrets")
      await press("Skip")
      await expect(page.getByLabel("Deploy key", { exact: true })).toBeVisible()
      await shot("add-key")
      await press("Check now")
      await expect(page.getByText("github.com did not accept the key yet.")).toBeVisible()
      await shot("add-key-refused")

      await secrets("https://gitlab.com/acme/blog-deploy.git", "HTTPS user and token")
      await page.getByLabel("Variable 1 name").fill("9LIVES")
      await press("Review change")
      await expect(page.getByText("Enter the token")).toBeVisible()
      await shot("add-token-invalid")
      result = "hang"
      await secrets("https://gitlab.com/acme/blog-deploy.git")
      await press("Skip")
      await expect(page.getByRole("button", { name: "Fetching" })).toBeVisible()
      await shot("add-fetching")

      const menu = async (item: string) => {
        await page.goto(url(`/hosts/${HOST_ID}/stacks`))
        await page.getByRole("button", { name: "Actions for monitoring" }).click()
        await page.getByRole("menuitem", { name: item, exact: true }).click()
      }
      detail = { ...m12.stackDetail, credentials: true }
      await menu("Edit secrets")
      await page.getByRole("button", { name: "Remove SMTP_PASSWORD" }).click()
      await shot("secrets")
      detail = { ...m12.stackDetailWorst, credentials: true }
      await menu("Edit secrets")
      await expect(page.getByLabel(/^New value of/).first()).toBeVisible()
      expect(await page.getByRole("dialog").evaluate((el) => el.scrollWidth <= el.clientWidth), "the form does not scroll sideways").toBe(true)
      await tall("secrets-worst")
      await menu("Rotate key")
      await shot("rotate")
      await press("Review change")
      await apply()
      await expect(page.getByLabel("Deploy key", { exact: true })).toBeVisible()
      await shot("rotated")
    })

    // UX-1, UX-9: the Stacks tab of a viewer and an operator, and of a host
    // without Docker.
    test(`stacks roles ${vp.width} ${theme}`, async ({ page }) => {
      for (const [scope, who] of [["read", "viewer"], ["operate", "operator"]] as const) {
        await page.unrouteAll({ behavior: "ignoreErrors" })
        await boot(page, here, scope)
        await page.goto(url(`/hosts/${HOST_ID}/stacks`))
        await expect(page.getByRole("table", { name: "Stacks" })).toBeVisible()
        await expect(page.getByRole("button", { name: /^Actions for/ })).toHaveCount(scope === "read" ? 0 : 3)
        await snap(page, here, "stacks", who)
        await page.getByRole("button", { name: "shop", exact: true }).click()
        await expect(page.getByRole("table", { name: "Deploy history" })).toBeVisible()
        await expect(page.getByRole("dialog").getByRole("button", { name: /^(Deploy|Check now|Update)$/ })).toHaveCount(scope === "read" ? 0 : 3)
        await expect(page.getByRole("dialog").getByRole("button", { name: /^(Edit secrets|Rotate key|Trust|Untrust|Edit|Delete)$/ })).toHaveCount(0)
        await expect(page.getByLabel("Deploy key", { exact: true })).toHaveCount(scope === "read" ? 0 : 1)
        await snap(page, here, "stacks", `sheet-${who}`)
      }
      await page.unrouteAll({ behavior: "ignoreErrors" })
      await boot(page, here, true, (h) => ({ ...h, modules: h.modules.map((m) => (m.id === "stacks" ? { ...m, available: false, reason: "Install Docker to use stacks: the Docker Engine does not answer" } : m)) }))
      await page.goto(url(`/hosts/${HOST_ID}/stacks`))
      await expect(page.getByRole("heading", { name: "Install Docker to use stacks" })).toBeVisible()
      await snap(page, here, "stacks", "docker-missing")
    })

    test(`docker-updates ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "docker-updates", state)
      const tab = url(`/hosts/${HOST_ID}/docker`)
      const table = page.getByRole("table", { name: "Docker containers" })
      const open = async (updates: m12.M12ImageUpdates, read?: unknown) => {
        await answerImages(page, updates, read)
        await page.goto(tab)
        await expect(table).toBeVisible()
      }
      await boot(page, here, true)

      await open(m12.imagesCurrent, "hang")
      await expect(page.getByLabel("Loading the image updates")).toBeVisible()
      await shot("loading")
      await open(m12.imagesCurrent, "error")
      await expect(page.getByText("Couldn't load the image updates")).toBeVisible()
      await shot("error")
      await open(m12.imagesCurrent, m12.imagesNeverChecked)
      await expect(page.getByText("Not checked yet")).toBeVisible()
      await shot("never")
      await page.route(/\/actions\/docker\.images\.check\/v1\/read$/, () => undefined)
      await page.getByRole("button", { name: "Check now" }).click()
      await expect(page.getByText("Checking, up to 5 min")).toBeVisible()
      await shot("checking")
      await open(m12.imagesCurrent)
      await expect(table.getByText("Current")).toHaveCount(2)
      await shot("current")
      await page.getByRole("tab", { name: "Update available" }).click()
      await expect(page.getByText("No container has an update")).toBeVisible()
      await shot("none")
      await open(m12.imagesEvery)
      await shot("available")
      await page.getByRole("tab", { name: "Could not check" }).click()
      await expect(table.getByText(/^(Unknown: |Not found, or private)/)).toHaveCount(8)
      await shot("unknown")
      await open(imagesWorst)
      await shot("worst")
    })

    test(`docker-updates projects ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "docker-updates", state)
      const project = (name: string) => page.getByRole("region", { name: `Project ${name}` })
      const open = async (updates: m12.M12ImageUpdates) => {
        await answerImages(page, updates)
        await page.goto(url(`/hosts/${HOST_ID}/docker`))
        await page.getByRole("tab", { name: "Projects" }).click()
        await expect(page.getByRole("list", { name: "Compose projects" })).toBeVisible()
      }
      await boot(page, here, true)
      await page.route(/\/actions\/stacks\.stack\.update\/v1\/plan$/, (r) => r.fulfill(json({ planId: "plan-update", hostId: HOST_ID, action: "stacks.stack.update", version: 1, inputHash: "sha256:fixture", diff: [{ op: "+", text: "service web: nginx:1.27 is pulled, and its container recreated when the image changed" }, { op: "+", text: "service redis: redis:7.4 is pulled, and its container recreated when the image changed" }, { op: " ", text: "the undo restores the images, not data the new version wrote" }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null })))
      const running = { id: "change-update", hostId: HOST_ID, action: "stacks.stack.update", version: 1, class: "compensable", state: "applying", actor: "user:admin", createdAt: m12.m12Now, updatedAt: m12.m12Now, revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null }
      await page.route(/\/actions\/stacks\.stack\.update\/v1\/apply$/, (r) => r.fulfill(json(running, 202)))
      await page.route(/\/api\/v1\/changes\/change-update$/, (r) => r.fulfill(json(running)))

      await open(m12.imagesEvery)
      await shot("projects")
      await page.getByRole("tab", { name: "Could not check" }).click()
      await expect(page.getByRole("region", { name: /^Project / })).toHaveCount(2)
      await shot("projects-unknown")
      await page.getByRole("tab", { name: "All" }).click()
      await project("shop").getByRole("button", { name: "Change automatic updates of shop" }).click()
      await expect(page.getByRole("button", { name: "Turn off" })).toBeVisible()
      await shot("window")
      await page.getByLabel("To", { exact: true }).fill("03:30")
      await expect(page.getByText("The window is at least 1 hour long")).toBeVisible()
      await shot("window-short")
      await discardForm(page)
      await project("shop").getByRole("button", { name: "Update shop" }).click()
      await expect(page.getByLabel("Planned changes")).toBeVisible()
      await shot("update")
      await page.getByRole("button", { name: "Apply" }).click()
      await expect(page.getByRole("dialog").getByRole("link", { name: "View change" })).toBeVisible()
      await page.keyboard.press("Escape")
      await expect(project("shop").getByText("Updating")).toBeVisible()
      await shot("updating")
      await open(imagesWorst)
      await shot("projects-worst")
    })

    test(`docker-updates roles ${vp.width} ${theme}`, async ({ page }) => {
      for (const [scope, who] of [["read", "viewer"], ["operate", "operator"]] as const) {
        const some = (n: number) => (scope === "read" ? 0 : n)
        await page.unrouteAll({ behavior: "ignoreErrors" })
        await boot(page, here, scope)
        await answerImages(page, m12.imagesEvery)
        await page.goto(url(`/hosts/${HOST_ID}/docker`))
        await expect(page.getByRole("table", { name: "Docker containers" }).getByText("Update available")).toHaveCount(2)
        await expect(page.getByRole("button", { name: "Check now" })).toHaveCount(some(1))
        await snap(page, here, "docker-updates", who)
        await page.getByRole("tab", { name: "Projects" }).click()
        await expect(page.getByRole("region", { name: "Project shop" })).toBeVisible()
        await expect(page.getByRole("button", { name: /^Update / })).toHaveCount(some(2))
        await expect(page.getByRole("button", { name: /^(Change|Up|Down|Pull|Restart) / })).toHaveCount(0)
        await expect(page.getByText("Set in the Databases tab")).toHaveCount(0)
        await snap(page, here, "docker-updates", `projects-${who}`)
      }
    })

    // The registry sign-ins: their tab in every state, the form, and the offers beside
    // the images that a registry keeps back.
    test(`docker-registries ${vp.width} ${theme}`, async ({ page }) => {
      const shot = (state: string) => snap(page, here, "docker-registries", state)
      const open = async (tab: string, output?: unknown) => {
        if (output !== undefined) await answerRead(page, "docker.registry.list", output)
        await page.goto(url(`/hosts/${HOST_ID}/docker?tab=${tab}`))
      }
      await boot(page, here, true)
      await answerImages(page, m12.imagesRefused)
      const LIST = /\/actions\/docker\.registry\.list\/v1\/read$/

      await open("registries", "hang")
      await expect(page.getByLabel("Loading the registry sign-ins")).toBeVisible()
      await expect(page.getByRole("tab", { name: "Registries" }), "the chosen tab is in sight").toBeInViewport({ ratio: 1 })
      await shot("loading")
      await open("registries", "error")
      await expect(page.getByText("Couldn't load the registry sign-ins")).toBeVisible()
      await shot("error")
      await page.unroute(LIST)
      await page.route(LIST, (r) => r.fulfill(json({ type: "about:blank", title: "Unavailable", status: 409, detail: "action docker.registry.list/v1 is unavailable on this host: agent schema unknown", code: "module.unavailable" }, 409)))
      await open("registries")
      await expect(page.getByText("Update the agent on this host to use registry sign-ins.")).toBeVisible()
      await shot("old-agent")
      await open("registries", { registries: [] })
      await expect(page.getByText("No registry sign-ins")).toBeVisible()
      await shot("empty")
      await open("registries", { registries: m12.signInsWorst })
      await expect(page.getByRole("table", { name: "Registry sign-ins" }).getByRole("row")).toHaveCount(21)
      await shot("worst")
      await open("registries", { registries: m12.signInsDefault })
      await expect(page.getByText("Unreadable")).toBeVisible()
      await shot("default")

      await page.getByRole("button", { name: "Sign in to a registry" }).click()
      const form = page.getByRole("dialog", { name: "Sign in to a registry" })
      await expect(form.getByLabel("Registry")).toBeFocused()
      await shot("form")
      await form.getByRole("button", { name: "Review change" }).click()
      await expect(form.getByText("Name the registry")).toBeVisible()
      await shot("form-missing")
      await page.route(/\/actions\/docker\.registry\.login\/v1\/plan$/, (r) => {
        const { detail, code, errors } = m12.signInRefusals.certificate
        return r.fulfill(json({ type: "about:blank", title: detail, status: 409, detail, code, errors }, 409))
      })
      await form.getByLabel("Registry").fill("registry.internal.example:5000")
      await form.getByLabel("User").fill("web-1")
      await form.getByLabel("Password or token").fill("a-token")
      await form.getByRole("button", { name: "Review change" }).click()
      await expect(form.getByLabel("Registry")).toBeFocused()
      await shot("form-refused")
      await discardForm(page)
      await expect(form).toBeHidden()

      for (const [updates, state] of [[m12.imagesRefused, "offers"], [m12.imagesAskedAgain, "offers-again"], [m12.imagesRefusedWorst, "offers-worst"]] as const) {
        await answerImages(page, updates)
        await open("containers")
        await expect(page.getByRole("table", { name: "Docker containers" }).getByRole("button", { name: /^Replace the sign-in to / }).first()).toBeVisible()
        await shot(state)
        await open("projects")
        await expect(page.getByRole("list", { name: "Compose projects" }).getByRole("button", { name: /^Replace the sign-in to / }).first()).toBeVisible()
        await shot(`${state}-projects`)
      }
    })

    // UX-1: what a viewer, an operator and an admin of this host only see of
    // the Backups tab.
    test(`backups roles ${vp.width} ${theme}`, async ({ page }) => {
      await boot(page, here, "operate", (h) => ({ ...h, scope: "admin" }))
      await answerRead(page, "backups.repo.list", { repos: [] })
      await page.goto(url(`/hosts/${HOST_ID}/backups`))
      await expect(page.getByText("Ask a fleet admin to set up a repository.")).toBeVisible()
      await snap(page, here, "backups", "host-admin")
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
