import { lazy } from "react"
import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Server } from "lucide-react"
import { Link, Route, Routes, useNavigate } from "react-router"
import { beforeEach, describe, expect, test, vi } from "vitest"
import { HOSTS_QUERY_KEY } from "@/api/client"
import type { Host, ModuleState } from "@/api/types"
import type { Summary } from "@/modules/hostinfo/summary-page"
import { fail2banInstalled } from "@/modules/m11-fixtures"
import { enabledModules, globalPages, hostCreateExtensions, moduleRegistry, moduleView } from "@/modules/registry"
import { rebootFixture } from "@/modules/system/fixtures"
import type { ModuleEntry } from "@/modules/types"
import { adminSession, makeChange, makePlan, memberSession, noHostYet, renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { HostPage } from "./host"

// What xterm hands the console for each key, as the surface opened last.
const terminal = vi.hoisted((): { type: (data: string) => void } => ({ type: () => undefined }))
vi.mock("@/modules/console/xterm-surface", () => ({
  openXterm: () => ({
    cols: 80,
    rows: 24,
    write: () => undefined,
    onData: (cb: (data: string) => void) => {
      terminal.type = cb
      return () => undefined
    },
    onResize: () => () => undefined,
    fit: () => undefined,
    focus: () => undefined,
    dispose: () => undefined,
  }),
}))

function state(id: string, enabled: boolean, available: boolean, reason: string | null = null): ModuleState {
  return { id, version: 1, enabled, available, reason, checkedAt: "2026-11-11T08:00:00Z" }
}

function host(modules: ModuleState[]): Host {
  return { id: "h1", name: "web-1", scope: "admin", isLocal: true, state: "enrolled", online: true, lastSeenAt: "2026-11-11T08:00:00Z", agentVersion: "1.0.0", protocolVersion: 1, os: "debian-12", arch: "amd64", supported: true, modules, ingestion: null }
}

function entry(id: string): ModuleEntry {
  return { id, label: id.toUpperCase(), icon: Server, routes: lazy(async () => ({ default: () => null })) }
}

const summary: Summary = {
  hostname: "web-1", os: { id: "debian", versionId: "13", prettyName: "Debian GNU/Linux 13 (trixie)" }, kernel: "6.12.0",
  arch: "amd64", uptimeSeconds: 60, bootTime: "2026-10-19T08:00:00Z", cpu: { model: "QEMU", logicalCount: 1 },
  memory: { totalBytes: 1073741824, availableBytes: 536870912 }, swap: { totalBytes: 0, freeBytes: 0 },
  load: { one: 0, five: 0, fifteen: 0 }, rootFs: { totalBytes: 1073741824, availableBytes: 536870912 }, darkpanelVersion: "0.1.0",
}

const HOSTS = "POST /api/v1/actions/core.host.list/v1/read"
const SUMMARY = "GET /api/v1/hosts/h1/resources/hostinfo/summary"
const STATUS = "POST /api/v1/hosts/h1/actions/core.update.status/v1/read"
const BUSY = { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the controller is busy", code: "unavailable" } }

function renderHost(path: string, modules: ModuleState[]) {
  const calls = stubFetch({ [HOSTS]: { body: { output: { hosts: [host(modules)] } } }, [SUMMARY]: { body: summary }, [STATUS]: { body: { output: { transactions: [] } } } })
  renderWithProviders(
    <Routes>
      <Route path="/hosts/:hostId" element={<HostPage />} />
      <Route path="/hosts/:hostId/:moduleId/*" element={<HostPage />} />
    </Routes>,
    { path },
  )
  return calls
}

test("a member who lost the last host reads how to get one, also with the page open", async () => {
  let lost = false
  stubFetch({ [HOSTS]: () => (lost ? noHostYet : { body: { output: { hosts: [{ ...host([]), scope: "read" }] } } }), [SUMMARY]: { body: summary }, [STATUS]: { body: { output: { transactions: [] } } } })
  const { client } = renderWithProviders(
    <Routes>
      <Route path="/hosts/:hostId" element={<HostPage />} />
    </Routes>,
    { path: "/hosts/h1", session: memberSession() },
  )
  await screen.findByRole("heading", { level: 1, name: "web-1" })
  lost = true
  await act(() => client.invalidateQueries({ queryKey: HOSTS_QUERY_KEY }))
  await screen.findByText("An admin can give you access to hosts.")
  expect(screen.queryByRole("alert")).toBeNull()
  expect(screen.queryByRole("heading", { name: "web-1" })).toBeNull()
})

test.each([
  ["a member", true, memberSession("operate"), true],
  ["an admin", true, adminSession, false],
  ["a member on another host", false, memberSession("operate"), false],
])("the controller's own host says to %s that members only look", async (_, isLocal, session, said) => {
  stubFetch({ [HOSTS]: { body: { output: { hosts: [{ ...host([]), isLocal, scope: "read" }] } } }, [SUMMARY]: { body: summary }, [STATUS]: { body: { output: { transactions: [] } } } })
  renderWithProviders(
    <Routes>
      <Route path="/hosts/:hostId" element={<HostPage />} />
    </Routes>,
    { path: "/hosts/h1", session },
  )
  await screen.findByRole("heading", { level: 1, name: "web-1" })
  expect(screen.queryByText("This is the controller's own host: members can only look here.") !== null).toBe(said)
})

describe("registry", () => {
  // Adding a module must not require editing this test (R14).
  test("registers the host-information module", () => {
    expect(moduleRegistry.find((m) => m.id === "hostinfo")?.label).toBe("Host information")
    expect(new Set(moduleRegistry.map((m) => m.id)).size).toBe(moduleRegistry.length)
  })

  test("tabs follow the registry order and only enabled modules", () => {
    const entries = [entry("alpha"), entry("beta"), entry("gamma"), entry("delta")]
    const h = host([state("gamma", false, true), state("beta", true, false, "docker is not installed"), state("alpha", true, true)])
    expect(enabledModules(entries, h).map((m) => m.id)).toEqual(["alpha", "beta"])
  })

  test.each([
    ["alpha", "pages", undefined],
    ["beta", "unavailable", "docker is not installed"],
    ["gamma", "not-enabled", undefined],
    ["delta", "not-enabled", undefined],
    ["omega", "not-enabled", undefined],
  ])("moduleView for %s is %s", (id, kind, reason) => {
    const entries = [entry("alpha"), entry("beta"), entry("gamma"), entry("delta")]
    const h = host([state("alpha", true, true), state("beta", true, false, "docker is not installed"), state("gamma", false, true)])
    const view = moduleView(entries, h, id)
    expect(view.kind).toBe(kind)
    expect(view.kind === "unavailable" ? view.reason : undefined).toBe(reason)
  })

  test("an entry with only a global page has no host tab and no host view", () => {
    const tailnet: ModuleEntry = {
      id: "tailnet", label: "Tailnet", icon: Server,
      global: { path: "tailnet", label: "Tailnet", routes: lazy(async () => ({ default: () => null })) },
    }
    const h = host([state("alpha", true, true), state("tailnet", true, true)])
    expect(enabledModules([entry("alpha"), tailnet], h).map((m) => m.id)).toEqual(["alpha"])
    expect(moduleView([entry("alpha"), tailnet], h, "tailnet").kind).toBe("not-enabled")
  })

  test("globalPages lists every global page in registry order", () => {
    const page = (path: string) => ({ path, label: path, routes: lazy(async () => ({ default: () => null })) })
    const entries: ModuleEntry[] = [
      { ...entry("alpha"), global: page("alpha") },
      entry("beta"),
      { id: "gamma", label: "Gamma", icon: Server, global: page("gamma") },
    ]
    expect(globalPages(entries).map((p) => p.path)).toEqual(["alpha", "gamma"])
  })

  test("hostCreateExtensions lists the extensions of modules enabled on the host", () => {
    const ext = (id: string) => ({ id, render: lazy(async () => ({ default: () => null })) })
    const entries: ModuleEntry[] = [
      { ...entry("alpha"), hostCreate: ext("alpha.join") },
      { ...entry("beta"), hostCreate: ext("beta.join") },
      entry("gamma"),
      { id: "delta", label: "Delta", icon: Server, hostCreate: ext("delta.join") },
    ]
    const h = host([state("alpha", true, true), state("beta", false, true), state("gamma", true, true), state("delta", true, false)])
    expect(hostCreateExtensions(entries, h).map((e) => e.id)).toEqual(["alpha.join", "delta.join"])
  })

  test("an unavailable module without a reason gets a default one", () => {
    const view = moduleView([entry("beta")], host([state("beta", true, false)]), "beta")
    expect(view.kind === "unavailable" ? view.reason : "").toBe("The module is unavailable on this host.")
  })

  test("a module the agent does not report shows its unreported view; a disabled one stays not enabled", () => {
    const withUnreported: ModuleEntry = { ...entry("alpha"), unreported: lazy(async () => ({ default: () => null })) }
    expect(moduleView([withUnreported], host([]), "alpha").kind).toBe("unreported")
    expect(moduleView([withUnreported], host([{ ...state("alpha", false, false, "not reported by the host yet"), checkedAt: null }]), "alpha").kind).toBe("unreported")
    expect(moduleView([withUnreported], host([state("alpha", false, true)]), "alpha").kind).toBe("not-enabled")
    expect(moduleView([entry("alpha")], host([]), "alpha").kind).toBe("not-enabled")
  })
})

describe("host page", () => {
  test("builds the tabs from the registry and renders the module's pages", async () => {
    renderHost("/hosts/h1/hostinfo", [state("hostinfo", true, true)])
    const tab = await screen.findByRole("link", { name: "Host information" })
    expect(tab.getAttribute("href")).toBe("/hosts/h1/hostinfo")
    expect(tab.getAttribute("aria-current")).toBe("page")
    expect(screen.getByRole("link", { name: "Overview" }).getAttribute("aria-current")).toBeNull()
    expect((await screen.findByText("Debian GNU/Linux 13 (trixie)")).textContent).toBe("Debian GNU/Linux 13 (trixie)")
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("web-1")
  })

  test("an enabled but unavailable module shows its tab with the reason", async () => {
    const calls = renderHost("/hosts/h1/hostinfo", [state("hostinfo", true, false, "/proc is not mounted")])
    expect((await screen.findByText("/proc is not mounted")).textContent).toBe("/proc is not mounted")
    expect(screen.getByText("Host information is unavailable").textContent).toBe("Host information is unavailable")
    expect(screen.getByRole("link", { name: "Host information" })).toBeTruthy()
    expect(calls.some((c) => c.path.includes("/resources/"))).toBe(false)
  })

  test("an unavailable module is asked for again, and its page opens once the host has what it lacked", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      let installed = false
      let recorded = false
      stubFetch({
        [HOSTS]: () => ({ body: { output: { hosts: [host([recorded ? state("hostinfo", true, true) : state("hostinfo", true, false, "install it")])] } } }),
        "GET /api/v1/hosts/h1/modules/hostinfo/availability": () => {
          recorded = installed
          return { body: { module: "hostinfo", available: installed, reason: installed ? null : "install it", actions: [] } }
        },
        [SUMMARY]: { body: summary },
      })
      renderWithProviders(
        <Routes>
          <Route path="/hosts/:hostId/:moduleId/*" element={<HostPage />} />
        </Routes>,
        { path: "/hosts/h1/hostinfo" },
      )
      await screen.findByText("install it")
      installed = true
      await act(() => vi.advanceTimersByTimeAsync(10_000))
      await screen.findByText("Debian GNU/Linux 13 (trixie)")
    } finally {
      vi.useRealTimers()
    }
  })

  test("a disabled module has no tab", async () => {
    renderHost("/hosts/h1/hostinfo", [state("hostinfo", false, true)])
    expect((await screen.findByText("This module is not enabled on this host.")).textContent).toBe("This module is not enabled on this host.")
    expect(screen.queryByRole("link", { name: "Host information" })).toBeNull()
  })

  test("UI-2: the host index opens the Overview tab, listed before the module tabs", async () => {
    renderHost("/hosts/h1", [state("hostinfo", true, true)])
    await screen.findByRole("heading", { level: 1, name: "web-1" })
    const nav = within(screen.getByRole("navigation", { name: "Page sections" }))
    expect(nav.getAllByRole("link").map((l) => l.textContent)).toEqual(["Overview", "Host information"])
    expect(nav.getByRole("link", { name: "Overview" }).getAttribute("aria-current")).toBe("page")
    expect(nav.getByRole("link", { name: "Host information" }).getAttribute("aria-current")).toBeNull()
    expect(screen.getByTestId("location").textContent).toBe("/hosts/h1")
  })

  test("UI-2: a host with no module enabled still opens the Overview tab", async () => {
    renderHost("/hosts/h1", [state("hostinfo", false, true)])
    await screen.findByRole("heading", { level: 1, name: "web-1" })
    const nav = within(screen.getByRole("navigation", { name: "Page sections" }))
    expect(nav.getAllByRole("link").map((l) => l.textContent)).toEqual(["Overview"])
  })

  test("an unknown host is reported", async () => {
    renderHost("/hosts/nope/hostinfo", [state("hostinfo", true, true)])
    expect((await screen.findByText("Host not found")).textContent).toBe("Host not found")
  })
})

// Socket stands in for WebSocket; the test opens it.
class Socket {
  static OPEN = 1
  static all: Socket[] = []
  url: string
  readyState = 0
  sent: string[] = []
  onopen: (() => void) | null = null

  constructor(url: string) {
    this.url = url
    Socket.all.push(this)
  }

  send(data: string | Uint8Array) {
    this.sent.push(typeof data === "string" ? data : new TextDecoder().decode(data))
  }

  close() {
    this.readyState = 3
  }

  open() {
    this.readyState = 1
    this.onopen?.()
  }
}

function Links() {
  const navigate = useNavigate()
  return (
    <>
      {["", "/console", "/fail2ban", "/jobs", "/system"].flatMap((tab) => [
        <Link key={`h1${tab}`} to={`/hosts/h1${tab}`}>{`web-1${tab}`}</Link>,
        <Link key={`h2${tab}`} to={`/hosts/h2${tab}`}>{`db-2${tab}`}</Link>,
      ])}
      <button onClick={() => void navigate(-1)}>Browser back</button>
    </>
  )
}

describe("switching to another host", () => {
  beforeEach(() => {
    Socket.all = []
    vi.stubGlobal("WebSocket", Socket)
  })

  const on = (...ids: string[]) => ids.map((id) => state(id, true, true))

  function renderHosts(path: string, modules: ModuleState[], routes: (id: string) => Record<string, StubHandler>, down = false) {
    const two = [host(modules), { ...host(modules), id: "h2", name: "db-2" }].map((h) => ({ ...h, isLocal: false }))
    const calls = stubFetch({ [HOSTS]: () => (down ? BUSY : { body: { output: { hosts: two } } }), ...routes("h1"), ...routes("h2") })
    const { client } = renderWithProviders(
      <>
        <Links />
        <Routes>
          <Route path="/hosts/:hostId" element={<HostPage />} />
          <Route path="/hosts/:hostId/:moduleId/*" element={<HostPage />} />
        </Routes>
      </>,
      { path },
    )
    const plans = () => calls.filter((c) => c.path.endsWith("/plan"))
    // read has the list of hosts read again, as any event of the fleet does.
    const read = (fails: boolean) => {
      down = fails
      return act(() => client.invalidateQueries({ queryKey: HOSTS_QUERY_KEY }))
    }
    return { user: userEvent.setup(), calls, plans, read }
  }

  async function connect(user: ReturnType<typeof userEvent.setup>, name: string) {
    const before = Socket.all.length
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await user.click(screen.getByRole("button", { name: "Verify" }))
    await waitFor(() => expect(Socket.all).toHaveLength(before + 1))
    act(() => Socket.all[before]!.open())
    return within(await screen.findByRole("region", { name: `Terminal on ${name}` })).findByText("Connected")
  }

  const ticket = (id: string) => ({ [`POST /api/v1/hosts/${id}/channels/console/terminal/ticket`]: { body: { ticket: `T-${id}` } } })

  // A dialog keeps the pointer from the page behind it, but not the browser's
  // Back button.
  const back = () => act(() => screen.getByText("Browser back").click())

  test("a terminal ends with its host's page, and the next host asks for a code of its own", async () => {
    const { user, calls } = renderHosts("/hosts/h1/console", on("console"), ticket)
    await connect(user, "web-1")
    await user.click(screen.getByRole("link", { name: "db-2/console" }))
    expect(await screen.findByRole("region", { name: "Terminal on db-2" })).toBeTruthy()
    act(() => terminal.type("reboot\r"))
    const [first] = Socket.all
    expect([first!.readyState, first!.sent]).toEqual([3, []])
    await connect(user, "db-2")
    act(() => terminal.type("uptime\r"))
    expect(Socket.all.map((s) => [new URL(s.url).pathname, s.sent])).toEqual([
      ["/api/v1/hosts/h1/channels/console/terminal", []],
      ["/api/v1/hosts/h2/channels/console/terminal", ["uptime\r"]],
    ])
    expect(calls.filter((c) => c.path.endsWith("/ticket")).map((c) => c.path.split("/")[4])).toEqual(["h1", "h2"])
  })

  test("a change asked for on one host is not planned on the next", async () => {
    const { user, plans } = renderHosts("/hosts/h2/system", on("system"), (id) => ({
      [`GET /api/v1/hosts/${id}/resources/system/reboot`]: { body: rebootFixture },
      [`GET /api/v1/hosts/${id}/modules/system/availability`]: { body: { module: "system", available: true, reason: null, actions: [] } },
      [`POST /api/v1/hosts/${id}/actions/system.host.reboot/v1/plan`]: { body: makePlan("system.host.reboot", { hostId: id, confirmation: "web-1" }) },
    }))
    await user.click(await screen.findByRole("link", { name: "web-1/system" }))
    await screen.findByRole("heading", { level: 1, name: "web-1" })
    await user.click(await screen.findByRole("button", { name: "Reboot" }))
    await user.type(await screen.findByLabelText("Type web-1 to confirm"), "web-1")
    back()
    await screen.findByRole("heading", { level: 1, name: "db-2" })
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(plans().map((c) => c.path)).toEqual(["/api/v1/hosts/h1/actions/system.host.reboot/v1/plan"])
  })

  test("a form shows the settings of its own host", async () => {
    const minutes = { h1: 45, h2: 90 }
    const { user } = renderHosts("/hosts/h1/fail2ban", on("fail2ban"), (id) => ({
      [`POST /api/v1/hosts/${id}/actions/fail2ban.status.get/v1/read`]: { body: { output: { ...fail2banInstalled, settings: { ...fail2banInstalled.settings, bantimeMinutes: minutes[id as "h1" | "h2"] } } } },
      [`POST /api/v1/hosts/${id}/actions/fail2ban.ban.list/v1/read`]: { body: { output: { bans: [] } } },
    }))
    const field = async () => (await screen.findByLabelText<HTMLInputElement>("Ban for (minutes)")).value
    expect(await field()).toBe("45")
    await user.click(screen.getByRole("link", { name: "db-2/fail2ban" }))
    await waitFor(async () => expect(await field()).toBe("90"))
    // Read before, so the form is there at once.
    await user.click(screen.getByRole("link", { name: "web-1/fail2ban" }))
    await user.type(await screen.findByLabelText("Ban for (minutes)"), "0")
    expect(await field()).toBe("450")
    await user.click(screen.getByRole("link", { name: "db-2/fail2ban" }))
    expect(await field()).toBe("90")
  })

  test("the overview starts anew: no open revoke, and no charts of the other host", async () => {
    const points = [0, 1].map((m) => ({ ts: `2026-11-24T09:0${m}:00Z`, cpu: 10, memUsed: 1, memTotal: 2, swapUsed: 0, swapTotal: 0, load1: 1, load5: 1, load15: 1, fs: [], net: [] }))
    const { user, plans } = renderHosts("/hosts/h2", on("metrics"), () => ({
      "POST /api/v1/actions/metrics.history.get/v1/read": ({ body }) =>
        (body as { input: { hostId: string } }).input.hostId === "h1"
          ? { body: { output: { hostId: "h1", range: "1h", resolution: "1m", points, status: null } } }
          : new Promise(() => undefined),
      "POST /api/v1/actions/core.host.revoke/v1/plan": { body: makePlan("core.host.revoke") },
    }))
    await user.click(await screen.findByRole("link", { name: "web-1" }))
    await screen.findByRole("img", { name: /^CPU/ })
    await user.click(screen.getByRole("button", { name: "Revoke host" }))
    await screen.findByLabelText("Planned changes")
    back()
    await screen.findByRole("heading", { level: 1, name: "db-2" })
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(plans().map((c) => c.body)).toEqual([{ input: { hostId: "h1" } }])
    expect(screen.queryByRole("img", { name: /^CPU/ })).toBeNull()
    expect(screen.getByRole("status", { name: "Loading the metrics" })).toBeTruthy()
  })

  test("a module that is off by default is turned off below its pages, and the dialog tells the end", async () => {
    let modules = [state("jobs", true, true)]
    const calls = stubFetch({
      [HOSTS]: () => ({ body: { output: { hosts: [host(modules)] } } }),
      "POST /api/v1/hosts/h1/actions/jobs.job.list/v1/read": { body: { output: { jobs: [], timers: [], cron: [] } } },
      "POST /api/v1/actions/core.module.disable/v1/plan": { body: makePlan("core.module.disable") },
      "POST /api/v1/actions/core.module.disable/v1/apply": () => {
        modules = [state("jobs", false, true)]
        return { body: makeChange("core.module.disable", null) }
      },
    })
    renderWithProviders(
      <Routes>
        <Route path="/hosts/:hostId/:moduleId/*" element={<HostPage />} />
      </Routes>,
      { path: "/hosts/h1/jobs" },
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Turn off Jobs" }))
    const dialog = await screen.findByRole("dialog", { name: "Turn off Jobs on web-1" })
    expect(within(dialog).getByText(/^No Darkpanel job starts .* A run in progress goes on\./)).toBeTruthy()
    await user.click(await within(dialog).findByRole("button", { name: "Turn off" }))
    expect(await screen.findByText("Off on this host")).toBeTruthy()
    expect(await within(dialog).findByText("Completed")).toBeTruthy()
    expect(calls.find((c) => c.path.includes("core.module.disable/v1/plan"))?.body).toEqual({ input: { hostId: "h1", moduleId: "jobs" } })
    await user.click(within(dialog).getAllByRole("button", { name: "Close" })[0]!)
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Enable" })))
    expect(screen.queryByRole("button", { name: "Turn off Jobs" })).toBeNull()
  })

  test("turning on one module is not planned for another that is off too", async () => {
    const off = ["console", "jobs"].map((id) => state(id, false, true))
    const { user, plans } = renderHosts("/hosts/h1/jobs", off, () => ({ "POST /api/v1/actions/core.module.enable/v1/plan": { body: makePlan("core.module.enable") } }))
    await screen.findByRole("heading", { level: 2, name: "Jobs" })
    await user.click(screen.getByRole("link", { name: "web-1/console" }))
    await screen.findByRole("heading", { level: 2, name: "Console" })
    await user.click(screen.getByRole("button", { name: "Enable" }))
    await screen.findByLabelText("Planned changes")
    back()
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe("/hosts/h1/jobs"))
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(plans().map((c) => c.body)).toEqual([{ input: { hostId: "h1", moduleId: "console" } }])
  })

  test("a Console turned off elsewhere says that it ended the terminal, and only where one was open", async () => {
    const said = "The Console was turned off, which ended this terminal."
    const modules = on("console")
    const { user, read } = renderHosts("/hosts/h1/console", modules, ticket)
    await connect(user, "web-1")
    modules[0] = state("console", false, true)
    await read(false)
    expect((await screen.findByRole("alert")).textContent).toBe(said)
    expect(screen.getByText("Off on this host")).toBeTruthy()
    await user.click(screen.getByRole("link", { name: "db-2/console" }))
    await screen.findByRole("heading", { level: 1, name: "db-2" })
    expect(screen.getByText("Off on this host")).toBeTruthy()
    expect(screen.queryByText(said)).toBeNull()
  })

  test("a list of hosts that cannot be read again leaves the page and its shell as they are", async () => {
    const { user, read } = renderHosts("/hosts/h1/console", on("console"), ticket)
    const connected = await connect(user, "web-1")
    await read(true)
    const alert = await screen.findByRole("alert")
    expect([connected.isConnected, Socket.all[0]!.readyState, document.title]).toEqual([true, 1, "web-1 · Console · Darkpanel"])
    expect(within(alert).getByText("Couldn't load the host: the controller is busy")).toBeTruthy()
    await read(false)
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull())
    act(() => terminal.type("uptime\r"))
    expect(Socket.all.map((s) => s.sent)).toEqual([["uptime\r"]])
  })

  test("a page whose first read failed comes back with Retry and gives the heading the focus", async () => {
    const { user, read } = renderHosts("/hosts/h1", [], () => ({}), true)
    expect(await screen.findByText("Couldn't load the host: the controller is busy")).toBeTruthy()
    expect(screen.queryByRole("heading", { level: 1 })).toBeNull()
    const retry = screen.getByRole("button", { name: "Retry" })
    retry.focus()
    await read(true)
    expect(document.activeElement).toBe(retry)
    await user.keyboard("{Enter}")
    await waitFor(() => expect(retry.getAttribute("aria-busy")).toBe("false"))
    expect(document.activeElement).toBe(retry)
    await read(false)
    const heading = await screen.findByRole("heading", { level: 1, name: "web-1" })
    await waitFor(() => expect(document.activeElement).toBe(heading))
  })

  test("the heading and the focus stay where they are", async () => {
    const { user } = renderHosts("/hosts/h1/console", on("console"), () => ({}))
    const heading = await screen.findByRole("heading", { level: 1, name: "web-1" })
    await user.click(await screen.findByRole("button", { name: "Cancel" }))
    const link = screen.getByRole("link", { name: "db-2/fail2ban" })
    await user.click(link)
    await waitFor(() => expect(heading.textContent).toBe("db-2"))
    expect(document.title).toBe("db-2 · Intrusion prevention · Darkpanel")
    expect(heading.isConnected).toBe(true)
    expect(document.activeElement).toBe(link)
  })
})
