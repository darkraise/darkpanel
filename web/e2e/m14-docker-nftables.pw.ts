import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import type { Change, DiffLine, Plan } from "../src/api/types"
import { backendLine } from "../src/modules/firewall/docker-backend"
import { dockerStates, fwStatus, type DockerState } from "../src/modules/firewall/fixtures"
import type { DockerStatus } from "../src/modules/firewall/types"
import { npInstance } from "../src/modules/npm/fixtures"
import { audit, inEveryView, load, picture } from "./board-walk"
import { HOST_ID, mockApi } from "./fixtures"
import { settle } from "./page-checks"

// Docker's firewall backend on the pages that tell of it: the integration card and its
// guide, the deploy form of Nginx Proxy Manager, and Docker's install and removal. Each
// state is audited for sideways scroll, cut text and WCAG 2.1 AA, and saved as
// m14-docker-nftables-<state>-<width>-<theme>.png to BOARDS_DIR, or to the Playwright
// results. Then the guide and the changes of the card by the keyboard alone.
test.describe.configure({ timeout: 240_000 })
test.use({ timezoneId: "UTC" })

const FIREWALL = `/hosts/${HOST_ID}/firewall`
const GUIDE = "Change Docker's firewall backend"
const OPENER = "How to change the backend"
const LOAD = "Load Darkpanel's table for Docker"
const TALLEST = 5000
// This one may be wider than the card, and scrolls in it.
const WIDE = ["Forward exemptions"]

const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: status < 400 ? "application/json" : "application/problem+json", body: JSON.stringify(body) })
const problem = (route: Route, status: number, code: string, detail: string) => json(route, { type: "about:blank", title: "Refused", status, detail, code }, status)

const STOPS = "UFW's default for routed traffic changes to deny, and this traffic stops: wg0 to eth0, eth0 to wg0; set manual: true to go on"

// The changes of the card, each with its plan and what the host is after it.
const CHANGES: Record<string, { diff: DiffLine[]; after: DockerState }> = {
  pinBackend: { diff: [{ op: "+", text: "/etc/docker/daemon.json: firewall-backend = iptables" }], after: "pinned" },
  gateOnly: {
    diff: [{ op: "+", text: "Darkpanel's table for Docker: written and loaded" }, { op: "+", text: "darkpanel-docker-gate.service: enabled" }],
    after: "prepared",
  },
  "firewall.docker.enable": {
    diff: [
      { op: "-", text: "default routed ACCEPT" }, { op: "+", text: "default routed DROP" },
      { op: "-", text: "docker integration off" }, { op: "+", text: "docker integration on" },
      { op: "+", text: "after.rules: Docker block written" }, { op: "+", text: "after6.rules: Docker block written" },
      { op: "+", text: "Darkpanel's table for Docker: written and loaded" }, { op: "+", text: "darkpanel-docker-gate.service: enabled" },
      { op: " ", text: "traffic forwarded from wg0 to eth0 stops; ufw route allow in on wg0 out on eth0 keeps it" },
      { op: " ", text: "traffic forwarded from eth0 to wg0 stops" },
    ],
    after: "nftables",
  },
  "firewall.docker.disable": {
    diff: [
      { op: "-", text: "docker integration on" }, { op: "+", text: "docker integration off" },
      { op: "-", text: "after.rules: Docker block removed" }, { op: "-", text: "after6.rules: Docker block removed" }, { op: "-", text: "Docker chains removed" },
      { op: "-", text: "Darkpanel's table for Docker: removed" }, { op: "-", text: "darkpanel-docker-gate.service: removed" },
      { op: " ", text: "UFW does not let routed traffic pass: published ports close, and containers lose their connections until the integration is on again" },
    ],
    after: "nftablesOff",
  },
}

interface Host {
  // What the next read of the integration answers.
  docker: DockerStatus | "hang" | "offline"
  ufwOn: boolean
  // Whether other traffic is forwarded through the host, which enabling would stop.
  forwards: boolean
  planned: { action: string; input: Record<string, unknown> }[]
}

// serve answers for a host in the given state, whose changes move it to another.
async function serve(page: Page, state: DockerState, opts: Partial<Parameters<typeof mockApi>[1]> = {}) {
  const host: Host = { docker: dockerStates[state], ufwOn: true, forwards: false, planned: [] }
  let change: Change | null = null
  const { unhandled } = await mockApi(page, { signedIn: true, ...opts })
  await page.route(/\/resources\/firewall\/docker$/, (r) => {
    if (host.docker === "hang") return
    return host.docker === "offline" ? problem(r, 503, "host.offline", "The host is offline") : json(r, host.docker)
  })
  await page.route(/\/resources\/firewall\/status$/, (r) => json(r, fwStatus({ active: host.ufwOn, rules: [] })))
  await page.route(/\/actions\/firewall\.docker\.\w+\/v1\/plan$/, (r) => {
    const action = /firewall\.docker\.\w+/.exec(r.request().url())![0]
    const { input } = r.request().postDataJSON() as { input: Record<string, unknown> }
    host.planned.push({ action, input })
    if (action === "firewall.docker.enable" && host.forwards && input.manual !== true) return problem(r, 409, "firewall.manual_required", STOPS)
    const plan: Plan = { planId: "plan-docker", hostId: HOST_ID, action, version: 1, inputHash: "sha256:fixture", diff: planned(host).diff, guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null }
    return json(r, plan)
  })
  await page.route(/\/actions\/firewall\.docker\.\w+\/v1\/apply$/, (r) => {
    host.docker = dockerStates[planned(host).after]
    const now = new Date()
    change = {
      id: "change-docker", hostId: HOST_ID, action: host.planned.at(-1)!.action, version: 1, class: "revertible", state: "pending", actor: "user:admin", createdAt: now.toISOString(), updatedAt: now.toISOString(),
      revertDeadline: new Date(now.getTime() + 60_000).toISOString(), output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null,
    }
    return json(r, change)
  })
  await page.route(/\/api\/v1\/changes\/change-docker(\/confirm)?$/, (r) => {
    if (r.request().url().endsWith("/confirm")) change = { ...change!, state: "confirmed", revertDeadline: null }
    return json(r, change)
  })
  return { host, unhandled }
}

const planned = ({ planned }: Host) => {
  const { action, input } = planned.at(-1)!
  return CHANGES[Object.keys(input).find((key) => key in CHANGES && action === "firewall.docker.repair") ?? action]!
}

const theCard = (page: Page) => page.getByRole("region", { name: "Docker integration" })
const button = (page: Page, name: string) => page.getByRole("button", { name, exact: true })

async function open(page: Page, state: DockerState) {
  await load(page, FIREWALL, theCard(page))
  const line = backendLine(dockerStates[state], true)
  if (line !== null) await expect(theCard(page).getByText(line.text.split("`")[0]!)).toBeVisible()
}

async function openGuide(page: Page) {
  await button(page, OPENER).click()
  const guide = page.getByRole("dialog", { name: GUIDE })
  await expect(guide).toBeVisible()
  return guide
}

// walk makes a test of each viewport and theme in which shot audits a state and saves the
// window, or what is given of it as a whole.
function walk(name: string, states: (page: Page, shot: (state: string, whole?: Locator) => Promise<void>) => Promise<void>) {
  inEveryView(`m14-docker-nftables ${name}`, async (page, suffix) => {
    await states(page, async (state, whole) => {
      await settle(page)
      await audit(page, WIDE)
      const path = picture(`m14-docker-nftables-${state}-${suffix}`)
      if (whole === undefined) return void (await page.screenshot({ path, animations: "disabled" }))
      // The shell scrolls inside its own container, so what is taller than the window needs a taller one.
      const window = page.viewportSize()!
      const height = await whole.evaluate((el) => el.scrollHeight)
      await page.setViewportSize({ width: window.width, height: Math.min(Math.max(window.height, height + 200), TALLEST) })
      await settle(page)
      await whole.screenshot({ path, animations: "disabled" })
      await page.setViewportSize(window)
    })
  })
}

const STATES = Object.keys(dockerStates) as DockerState[]

walk("card on iptables", async (page, shot) => {
  const { host } = await serve(page, "pinned")
  for (const state of STATES.filter((s) => dockerStates[s].backend?.strategy !== "nftables")) {
    host.docker = dockerStates[state]
    await open(page, state)
    await shot(`card-${state}`, theCard(page))
  }
})

walk("card on nftables", async (page, shot) => {
  const { host } = await serve(page, "nftables")
  for (const state of STATES.filter((s) => dockerStates[s].backend?.strategy === "nftables")) {
    host.docker = dockerStates[state]
    await open(page, state)
    await shot(`card-${state}`, theCard(page))
  }
})

walk("card while it is read, and a tip", async (page, shot) => {
  const { host } = await serve(page, "nextNftables")
  host.docker = "hang"
  const loading = page.getByRole("status", { name: "Loading the Docker integration" })
  await load(page, FIREWALL, loading)
  await loading.scrollIntoViewIfNeeded()
  await shot("card-loading")

  host.docker = dockerStates.nextNftables
  await open(page, "nextNftables")
  await button(page, "About: IPv4 forwarding is not turned on at boot.").hover()
  await expect(page.getByRole("tooltip")).toContainText("After the next start Docker does not start.")
  await shot("card-tip")
  await page.keyboard.press("Escape")

  // Read every 5 seconds while the table is not there, and tried twice more before it says so.
  host.docker = "offline"
  const error = page.getByText(/^Couldn't load the Docker integration: /)
  await expect(error).toBeVisible({ timeout: 20_000 })
  await expect(theCard(page), "the last card stays").toBeVisible()
  await error.scrollIntoViewIfNeeded()
  await shot("card-error")
})

walk("card of a viewer", async (page, shot) => {
  await serve(page, "nextNftables", { m11: "read" })
  await open(page, "nextNftables")
  await expect(button(page, "Prepare now")).toHaveCount(0)
  await shot("card-viewer", theCard(page))
  await shot("guide-viewer", await openGuide(page))
})

walk("guide", async (page, shot) => {
  const { host } = await serve(page, "pinned")
  const guides: [state: DockerState, name: string, ufwOn?: boolean][] = [
    ["nextNftables", "to-nftables-lacking"], ["prepared", "to-nftables-prepared"], ["nftables", "to-iptables"], ["offAtBoot", "to-nftables-off-at-boot"], ["notStarting", "not-starting"], ["nextAgainst", "named-against"], ["off", "integration-off"], ["pinned", "ufw-off", false],
    ["oldDocker", "old-docker"], ["foreignTable", "foreign-table"],
  ]
  for (const [state, name, ufwOn = true] of guides) {
    host.docker = dockerStates[state]
    host.ufwOn = ufwOn
    await load(page, FIREWALL, button(page, OPENER))
    await shot(`guide-${name}`, await openGuide(page))
  }
  host.docker = { ...dockerStates.unsupported, enabled: false }
  host.ufwOn = true
  await load(page, FIREWALL, button(page, OPENER))
  await shot("guide-way-out", await openGuide(page))
})

walk("changes", async (page, shot) => {
  const { host } = await serve(page, "nftablesOpen")
  const plan = page.getByLabel("Planned changes")
  host.forwards = true
  await open(page, "nftablesOpen")
  await button(page, "Enable integration").click()
  await expect(page.getByRole("dialog", { name: "This changes more than Darkpanel's own rules" }).getByText(STOPS)).toBeVisible()
  await shot("question-forwarded")
  await button(page, "Change it anyway").click()
  await expect(plan).toContainText("default routed DROP")
  await shot("change-enable")

  for (const [state, name, title] of [["nftables", "Disable integration", "disable"], ["unpinned", "Keep iptables", "keep"], ["nextNftables", "Prepare now", "prepare"]] as const) {
    host.docker = dockerStates[state]
    await open(page, state)
    await button(page, name).click()
    await expect(plan).toBeVisible()
    await shot(`change-${title}`)
  }
})

walk("Nginx Proxy Manager", async (page, shot) => {
  const { host } = await serve(page, "nftablesOff")
  const absent = npInstance({ deployed: false, containerId: "", image: "", running: false, apiReady: false, public: "no", adminEmail: "" })
  await page.route(/\/actions\/npm\.instance\.status\/v1\/read$/, (r) => json(r, { output: absent }))
  const deploy = button(page, "Deploy Nginx Proxy Manager")
  await load(page, `/hosts/${HOST_ID}/npm`, deploy)
  await deploy.click()
  await expect(page.getByRole("link", { name: "Open the firewall" })).toBeVisible()
  await shot("npm-closed")
  host.docker = dockerStates.nftablesOpen
  await load(page, `/hosts/${HOST_ID}/npm`, deploy)
  await deploy.click()
  await expect(page.getByText("Ports 80 and 443 will be open to everyone over IPv4.")).toBeVisible()
  await shot("npm-open")
})

walk("install and removal of Docker", async (page, shot) => {
  await serve(page, "missing", { systemState: "dockerAbsent" })
  for (const tab of ["docker", "system"]) {
    const install = button(page, "Install Docker")
    await load(page, `/hosts/${HOST_ID}/${tab}`, install)
    await install.click()
    await expect(page.getByRole("checkbox", { name: "Keep Docker on iptables" })).toBeChecked()
    await expect(page.getByLabel("Planned changes")).toBeVisible()
    await shot(`install-${tab}`)
  }
  await serve(page, "nftables", { systemState: "default" })
  const uninstall = button(page, "Uninstall")
  await load(page, `/hosts/${HOST_ID}/system`, uninstall)
  await uninstall.click()
  await expect(page.getByText("Published ports close and containers lose their connections at once.")).toBeVisible()
  await shot("uninstall-closed")
})

// tabTo presses Tab until target has the focus, as a keyboard user reaches it.
async function tabTo(page: Page, target: Locator) {
  for (let i = 0; i < 120 && !(await target.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Tab")
  await expect(target).toBeFocused()
}

async function press(page: Page, target: Locator) {
  await expect(target).toBeEnabled()
  await tabTo(page, target)
  await page.keyboard.press("Enter")
}

// carryOut applies the change of the open dialog, confirms it and closes the dialog.
async function carryOut(page: Page, title: string, line: string) {
  const dialog = page.getByRole("dialog", { name: title })
  await expect(dialog.getByLabel("Planned changes")).toContainText(line)
  await press(page, dialog.getByRole("button", { name: "Apply" }))
  await press(page, dialog.getByRole("button", { name: "Confirm" }))
  await expect(dialog.getByTestId("change-done")).toContainText("Confirmed")
  // The cross of a dialog is called Close as well.
  await press(page, dialog.locator(".dr-overlay-footer").getByRole("button", { name: "Close" }))
  await expect(page.getByRole("dialog")).toHaveCount(0)
}

test("the guide by keyboard", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"])
  const { unhandled } = await serve(page, "nextNftables")
  await open(page, "nextNftables")
  const opener = button(page, OPENER)
  await press(page, opener)
  const guide = page.getByRole("dialog", { name: GUIDE })
  await expect(guide.getByRole("heading", { name: GUIDE }), "the guide begins at its title").toBeFocused()
  const copy = guide.getByRole("button", { name: /^Copy: / })
  await expect(copy).toHaveCount(4)
  await press(page, copy.first())
  await expect(copy.first().locator("[role=status][aria-live=polite]")).toHaveText("Copied")
  expect(await page.evaluate(() => navigator.clipboard.readText())).toContain("net.ipv4.ip_forward = 1")
  for (const next of [copy.nth(1), guide.getByRole("button", { name: "Prepare now" }), copy.nth(2), copy.nth(3), guide.locator(".dr-overlay-footer").getByRole("button", { name: "Close" })]) {
    await page.keyboard.press("Tab")
    await expect(next).toBeFocused()
  }
  await page.keyboard.press("Escape")
  await expect(guide).toHaveCount(0)
  await expect(opener).toBeFocused()
  expect(unhandled).toEqual([])
})

test("Prepare now from the guide by keyboard", async ({ page }) => {
  const { host, unhandled } = await serve(page, "nextNftables")
  await open(page, "nextNftables")
  await press(page, button(page, OPENER))
  await press(page, page.getByRole("dialog", { name: GUIDE }).getByRole("button", { name: "Prepare now" }))
  await expect(page.getByRole("dialog", { name: GUIDE }), "the guide closes first").toHaveCount(0)
  await carryOut(page, LOAD, "Darkpanel's table for Docker: written and loaded")
  await expect(button(page, OPENER), "the focus is back where the guide was opened").toBeFocused()
  await expect(theCard(page).getByText("Prepared for nftables")).toBeVisible()
  expect(host.planned).toEqual([{ action: "firewall.docker.repair", input: { gateOnly: true } }])
  expect(unhandled).toEqual([])
})

for (const [name, state, title, line, after] of [
  ["Prepare now", "nextNftables", LOAD, "Darkpanel's table for Docker: written and loaded", "Prepared for nftables"],
  ["Keep iptables", "unpinned", "Keep Docker on iptables", "/etc/docker/daemon.json: firewall-backend = iptables", "Docker uses iptables, and"],
] as const) {
  test(`${name} by keyboard`, async ({ page }) => {
    const { unhandled } = await serve(page, state)
    await open(page, state)
    await press(page, button(page, name))
    await carryOut(page, title, line)
    await expect(theCard(page).getByText(after)).toBeVisible()
    await expect(button(page, name)).toHaveCount(0)
    await expect(theCard(page), "the button is gone, so the card has the focus").toBeFocused()
    expect(unhandled).toEqual([])
  })
}

test("enable on nftables, which stops other traffic, by keyboard", async ({ page }) => {
  const { host, unhandled } = await serve(page, "nftablesOpen")
  host.forwards = true
  await open(page, "nftablesOpen")
  await press(page, button(page, "Enable integration"))
  await expect(page.getByRole("dialog", { name: "This changes more than Darkpanel's own rules" })).toContainText("wg0 to eth0, eth0 to wg0")
  await press(page, button(page, "Change it anyway"))
  await carryOut(page, "Enable the Docker integration", "default routed DROP")
  await expect(theCard(page)).toBeFocused()
  expect(host.planned.map(({ input }) => input)).toEqual([{}, { manual: true }])
  expect(unhandled).toEqual([])
})
