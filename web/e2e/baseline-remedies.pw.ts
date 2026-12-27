import { readFileSync } from "node:fs"
import { expect, test, type Locator, type Page } from "@playwright/test"
import type { DockerStatus, FirewallStatus } from "../src/modules/firewall/types"
import * as m11 from "../src/modules/m11-fixtures"
import type { AutoUpdates, InstalledPackage, RebootState, Updates } from "../src/modules/system/types"
import { HOST_ID, mockApi } from "./fixtures"

// Each remedy of the security check that leads to a page: the page opens on a host
// that has the finding, for somebody with the scope that the remedy names, and
// shows every control by the name that the remedy gives it. The rules write the
// file; a new remedy fails here until its state is added below.
interface Remedy {
  check: string
  cause: string
  page: string
  scope: "operate" | "admin"
  controls: string[]
}
const remedies = JSON.parse(readFileSync(new URL("../src/modules/baseline/remedies.json", import.meta.url), "utf8")) as Remedy[]

// The answers of the reads that make the state, by the name of an action or a
// resource. Any other read answers as mockApi does.
type Answers = Record<string, unknown>
type Controls = Record<string, (page: Page) => Locator>

interface State {
  answers: Answers
  // The controls that the steps leave behind them.
  before?: Controls
  // What the remedy says to do before its last control can be pressed.
  steps?: (page: Page) => Promise<void>
  controls: Controls
  // What shows that the page is there, for a remedy that names no control.
  shows?: (page: Page) => Locator
}

const button = (name: string) => (page: Page) => page.getByRole("button", { name, exact: true })
// worded is a button whose name for screen readers says more than its words.
const worded = (name: string, words: string) => (page: Page) => button(name)(page).filter({ hasText: new RegExp(`^${words}$`) })
const item = (name: string) => (page: Page) => page.getByRole("menuitem", { name, exact: true })
const inForm = (find: (form: Locator) => Locator) => (page: Page) => find(page.getByRole("dialog", { name: "Edit SSH hardening on web-1" }))
const enabled = async (control: Locator) => expect(control).toBeEnabled()

// ---- Users and SSH

// hardening is a host whose sshd lets nobody in with a password but for what
// effective says; the form shows that.
function hardening(effective: Partial<typeof m11.sshdState.effective>, controls: Controls): State {
  const strict = { passwordAuthentication: false, kbdInteractiveAuthentication: false, permitRootLogin: "no" }
  const edit = button("Edit hardening")
  return {
    answers: { "users.sshd.get": { ...m11.sshdState, effective: { ...m11.sshdState.effective, ...strict, ...effective } } },
    before: { "Edit hardening": edit },
    steps: (page) => edit(page).click(),
    controls,
  }
}

const on = (name: string) => inForm((form) => form.getByRole("switch", { name, exact: true, checked: true }))
const menuOf = (account: m11.M11Account): Pick<State, "answers" | "steps"> => ({
  answers: { "users.user.list": { accounts: [...m11.accountsDefault, account] } },
  steps: (page) => button(`Actions for ${account.name}`)(page).click(),
})
const anna: m11.M11Account = { name: "anna", uid: 1100, home: "/home/anna", shell: "/bin/bash", groups: ["anna"], sudo: false, locked: false, passwordSet: true, keys: 1 }

// ---- System

const updates = (over: Partial<Updates>): Updates => ({ upgradable: [], removals: [], heldBack: [], refreshedAt: "2026-12-22T10:00:00Z", failedSources: [], dpkgInterrupted: false, ...over })
const installed = (name: string): InstalledPackage => ({ name, version: "1.0-1", arch: "amd64", description: "", protected: null })
const autoUpdates = (over: AutoUpdates) => ({ "system.autoupdates": over })
const reboot: RebootState = { required: true, packages: ["linux-image-amd64"], kernel: { running: "6.1.0-28-amd64", newest: "6.1.0-30-amd64" }, services: [] }
const upgrade = { "Upgrade selected": button("Upgrade selected") }

// lookFor searches the packages for one that is not installed.
const lookFor = (name: string): Pick<State, "answers" | "steps"> => ({
  answers: { "system.packages.search": [{ name, candidate: "0.36.2-1", installed: false }] },
  steps: (page) => page.getByRole("searchbox", { name: "Find a package to install" }).fill(name),
})
const installUFW: State = { ...lookFor("ufw"), controls: { Install: worded("Install ufw", "Install") } }

// ---- Firewall

const firewall = ({ active = true, incoming = "DROP", routed = "DROP", integration = true }: { active?: boolean; incoming?: "ACCEPT" | "DROP"; routed?: "ACCEPT" | "DROP"; integration?: boolean }): Answers => ({
  "firewall.status": {
    supported: true, unsupported: [], active, inSync: true, outOfSync: [],
    configured: { enabled: active, logLevel: "low", ipv6: true, defaults: { incoming, outgoing: "ACCEPT", routed } },
    loaded: { variant: "nft", ipv6: true, sysctl: {}, chains: [] },
    rules: [{ id: "01JE0000000000000000000R01", action: "allow", direction: "in", proto: "tcp", from: "any", to: "any", toPort: "6379", family: "both", origin: "darkpanel" }],
  } satisfies FirewallStatus,
  "firewall.docker": {
    available: true, version: "29.9.1", driver: "iptables", dockerVariant: "nft", ufwVariant: "nft", rawProtection: true, supported: true, enabled: integration, health: integration ? "ok" : "off",
    networks: [], settings: { privateSources: ["10.0.0.0/8"], forwardExemptions: [] }, rules: [], bindings: [],
  } satisfies DockerStatus,
})
const turnOn = { "Add rule": button("Add rule"), Enable: button("Enable") }
const integrate = { "Enable integration": button("Enable integration") }
const choice = (name: string) => (page: Page) => page.getByRole("radiogroup", { name, exact: true })
const policy = { "Default policy for": choice("Default policy for"), Policy: choice("Policy"), "Set default policy": button("Set default policy") }

// refuse sets the policy of a direction to deny, as far as the button that asks
// for the change.
const refuse = (direction: "incoming" | "routed") => async (page: Page) => {
  await choice("Default policy for")(page).getByRole("radio", { name: direction, exact: true }).click()
  await choice("Policy")(page).getByRole("radio", { name: "deny", exact: true }).click()
  await enabled(button("Set default policy")(page))
}

// ---- Kernel parameters: the value that the finding is about, and the one to set.

const KEYS: Record<string, [live: string, set: string]> = {
  "kernel.randomize_va_space": ["0", "2"],
  "kernel.unprivileged_bpf_disabled": ["0", "2"],
  "fs.protected_symlinks": ["0", "1"],
  "fs.protected_hardlinks": ["0", "1"],
  "fs.protected_fifos": ["0", "1"],
  "fs.protected_regular": ["0", "1"],
  "fs.suid_dumpable": ["1", "0"],
  "net.ipv4.tcp_syncookies": ["0", "1"],
  "kernel.dmesg_restrict": ["0", "1"],
  "kernel.yama.ptrace_scope": ["0", "1"],
  "kernel.kptr_restrict": ["0", "1"],
  "kernel.apparmor_restrict_unprivileged_userns": ["0", "1"],
}
const tuning: Answers = {
  "tuning.sysctl.get": {
    file: "/etc/sysctl.d/99-zz-darkpanel.conf",
    keys: Object.entries(KEYS).map(([key, [live]]) => ({ key, help: "", kind: "integer", min: "0", max: "2", choices: [], live, set: "", laterFiles: [], owner: "", unavailable: "" })),
  },
}

function kernel(key: string): State {
  const field = (page: Page) => page.getByRole("textbox", { name: `${key} at boot`, exact: true })
  return {
    answers: tuning,
    steps: async (page) => {
      await field(page).fill(KEYS[key][1])
      await enabled(button("Review changes")(page))
    },
    controls: { [key]: field, "Review changes": button("Review changes") },
  }
}

const containers: State = { answers: {}, controls: {}, shows: (page) => page.getByRole("table", { name: "Docker containers" }) }
const packages = (name: string): Answers => ({ "system.packages": [installed("curl"), installed(name)] })

const rootLogin = hardening({ permitRootLogin: "yes" }, {
  "Root login": inForm((form) => form.getByText("Root login", { exact: true })),
  "Keys only": (page) => page.getByRole("option", { name: "Keys only", exact: true }),
})

// STATES has the state of a host for each remedy with a page: by its check and
// cause where a page has several for one cause, else by its page and cause.
const STATES: Record<string, State> = {
  "users settings": {
    ...rootLogin,
    steps: async (page) => {
      await rootLogin.steps?.(page)
      await page.getByRole("combobox", { name: "Root login" }).click()
    },
  },
  "users password": hardening({ passwordAuthentication: true }, { "Password login": on("Password login") }),
  "users keyboard": hardening({ kbdInteractiveAuthentication: true }, { "Keyboard-interactive login": on("Keyboard-interactive login") }),
  "users both": hardening({ passwordAuthentication: true, kbdInteractiveAuthentication: true }, { "Password login": on("Password login"), "Keyboard-interactive login": on("Keyboard-interactive login") }),
  "users account": { ...menuOf(anna), controls: { Keys: item("Keys") } },
  "accounts.empty-password user": { ...menuOf({ ...anna, passwordSet: false }), controls: { "Set password": item("Set password") } },
  "accounts.weak-hash user": { ...menuOf(anna), controls: { "Set password": item("Set password") } },

  "fail2ban not_installed": { answers: { "fail2ban.status.get": m11.fail2banNotInstalled }, controls: { "Install fail2ban": button("Install fail2ban") } },

  "system missing": { answers: autoUpdates({ installed: false, enabled: false }), controls: { "Install unattended-upgrades": button("Install unattended-upgrades") } },
  "system off": { answers: autoUpdates({ installed: true, enabled: false }), controls: { "Security updates": (page) => page.getByRole("switch", { name: "Security updates", exact: true, checked: false }) } },
  "system due": { answers: { "system.reboot": reboot }, steps: (page) => enabled(button("Reboot")(page)), controls: { Reboot: button("Reboot") } },
  "system refresh": { answers: { "system.updates": updates({ refreshedAt: "2026-12-10T10:00:00Z" }) }, steps: (page) => enabled(button("Refresh")(page)), controls: { Refresh: button("Refresh") } },
  "system no_debian_archive": { answers: { "system.updates": updates({}) }, steps: (page) => enabled(button("Refresh")(page)), controls: { Refresh: button("Refresh") } },
  "system no_ubuntu_archive": { answers: { "system.updates": updates({}) }, steps: (page) => enabled(button("Refresh")(page)), controls: { Refresh: button("Refresh") } },

  // The page ticks the security updates by itself, those of a vendor not.
  "updates.security waiting": {
    answers: { "system.updates": updates({ upgradable: [{ name: "openssl", from: "3.0.15-1", to: "3.0.17-1", origin: "Debian-Security:12/stable-security", security: true }] }) },
    steps: (page) => enabled(button("Upgrade selected")(page)),
    controls: upgrade,
  },
  "packages.vendor-behind waiting": {
    answers: { "system.updates": updates({ upgradable: [{ name: "docker-ce", from: "5:27.3.1-1", to: "5:29.1.0-1", origin: "Docker:bookworm", security: false }] }) },
    steps: async (page) => {
      await page.getByRole("checkbox", { name: "docker-ce", exact: true }).click()
      await enabled(button("Upgrade selected")(page))
    },
    controls: upgrade,
  },
  // They can be ticked once the command has released them.
  "updates.security held": { answers: { "system.updates": updates({ heldBack: [{ name: "openssl", version: "3.0.17-1", reason: "held", security: true }] }) }, controls: upgrade },
  "packages.vendor-behind held": { answers: { "system.updates": updates({ heldBack: [{ name: "docker-ce", version: "5:29.1.0-1", reason: "held", security: false }] }) }, controls: upgrade },

  "packages.unsupported installed": { answers: packages("pdns-server"), controls: {}, shows: (page) => page.getByRole("table", { name: "Installed packages" }).getByText("pdns-server", { exact: true }) },
  "services.legacy installed": { answers: packages("telnetd"), controls: { Remove: worded("Remove telnetd", "Remove") } },
  "system/packages missing": installUFW,
  "system/packages docker_missing": installUFW,

  "firewall off": { answers: firewall({ active: false }), steps: (page) => enabled(button("Enable")(page)), controls: turnOn },
  "firewall open_by_default": { answers: firewall({ incoming: "ACCEPT" }), steps: refuse("incoming"), controls: policy },
  "net.forwarding open_by_default": { answers: firewall({ routed: "ACCEPT" }), steps: refuse("routed"), controls: policy },
  "firewall ufw": { answers: firewall({}), controls: { Delete: worded("Delete rule 1", "Delete"), "Add rule": button("Add rule") } },
  "firewall docker": { answers: firewall({ integration: false }), steps: (page) => enabled(button("Enable integration")(page)), controls: integrate },
  "firewall docker_off": { answers: firewall({ active: false, integration: false }), controls: { ...turnOn, ...integrate } },
  "firewall docker_open_by_default": { answers: firewall({ incoming: "ACCEPT", integration: false }), steps: refuse("incoming"), controls: { ...policy, ...integrate } },

  "docker darkpanel": containers,
  "docker mount": containers,
  "docker privileged": containers,
  "docker capability": containers,
  "docker processes": containers,
  "docker unconfined": containers,

  "services stopped": {
    answers: { "services.unit.list": { units: [{ name: "chrony.service", type: "service", description: "chrony, an NTP client/server", load: "loaded", active: "inactive", sub: "dead", enabled: "disabled" }] } },
    steps: (page) => button("Actions for chrony.service")(page).click(),
    controls: { Start: item("Start"), "View logs": item("View logs") },
  },

  ...Object.fromEntries(Object.keys(KEYS).map((key) => [`tuning ${key}`, kernel(key)])),
}

const keyOf = ({ check, page, cause }: Remedy) => (`${check} ${cause}` in STATES ? `${check} ${cause}` : `${page} ${cause}`)

async function open(page: Page, remedy: Remedy, answers: Answers) {
  const scope = remedy.scope === "admin" ? true : "operate"
  await mockApi(page, { signedIn: true, m11: scope, systemState: "default" })
  for (const [name, answer] of Object.entries(answers)) {
    const [module = "", resource = ""] = name.split(".")
    const json = (body: unknown) => ({ status: 200, contentType: "application/json", body: JSON.stringify(body) })
    await page.route(new RegExp(`/actions/${name.replaceAll(".", "\\.")}/v1/read$`), (r) => r.fulfill(json({ output: answer })))
    await page.route(new RegExp(`/resources/${module}/${resource}$`), (r) => r.fulfill(json(answer)))
  }
  await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}/hosts/${HOST_ID}/${remedy.page}`)
}

test("every check has a remedy, and every remedy with a page a state", () => {
  expect(new Set(remedies.map((r) => r.check)).size).toBe(43)
  const led = remedies.filter((r) => r.page !== "")
  expect(led.filter((r) => STATES[keyOf(r)] === undefined)).toEqual([])
  expect(remedies.filter((r) => r.page === "" && r.controls.length > 0)).toEqual([])
  expect(Object.keys(STATES).filter((key) => !led.some((r) => keyOf(r) === key)), "states that no remedy needs").toEqual([])
})

// Remedies that several checks share are looked at once.
const shared = new Map<string, Remedy[]>()
for (const remedy of remedies.filter((r) => r.page !== "")) {
  const key = `${keyOf(remedy)} (${remedy.scope}: ${remedy.controls.join(", ")})`
  shared.set(key, [...(shared.get(key) ?? []), remedy])
}

for (const [key, [remedy]] of shared) {
  test(`remedy: ${key}`, async ({ page }) => {
    const { answers, before = {}, steps, controls, shows } = STATES[keyOf(remedy)]
    expect(remedy.controls.filter((name) => !(name in { ...before, ...controls })), "controls that the state above does not place").toEqual([])
    const look = async (where: Controls) => {
      for (const name of remedy.controls.filter((n) => n in where)) await expect(where[name](page), name).toBeVisible()
    }
    await open(page, remedy, answers)
    await look(before)
    await steps?.(page)
    await look(controls)
    if (shows !== undefined) await expect(shows(page)).toBeVisible()
  })
}
