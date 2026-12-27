import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import type { Host } from "@/api/types"
import { STACKED_FRAME } from "@/lib/table"
import { makeHost, memberSession, noHostYet, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { HostsPage } from "./hosts"

const HOSTS = "POST /api/v1/actions/core.host.list/v1/read"
const TABLE = { path: "/?view=table" }

const hosts: Host[] = [
  {
    id: "h1", name: "web-1", scope: "admin", isLocal: true, state: "enrolled", online: true, lastSeenAt: "2026-11-11T08:00:00Z", agentVersion: "1.0.0", protocolVersion: 1, os: "debian-12", arch: "amd64", supported: true,
    modules: [
      { id: "hostinfo", version: 1, enabled: true, available: true, reason: null, checkedAt: null },
      { id: "docker", version: 1, enabled: true, available: false, reason: "docker is not installed", checkedAt: null },
      { id: "ufw", version: 1, enabled: false, available: true, reason: null, checkedAt: null },
    ],
    ingestion: { ok: true, since: "2026-10-21T08:00:00Z", error: null },
  },
  { id: "h2", name: "db-1", scope: "admin", isLocal: false, state: "enrolled", online: false, lastSeenAt: null, agentVersion: "1.0.0", protocolVersion: 1, os: "debian-12", arch: "amd64", supported: true, modules: [], ingestion: null },
]

test("lists hosts with the local marker", async () => {
  const calls = stubFetch({ [HOSTS]: { body: { output: { hosts } } } })
  renderWithProviders(<HostsPage />, TABLE)
  const link = await screen.findByRole("link", { name: "web-1" })
  expect(link.getAttribute("href")).toBe("/hosts/h1")
  const row = link.closest("tr")
  if (row === null) throw new Error("no row")
  const cells = within(row)
  expect(cells.getByText("This controller").textContent).toBe("This controller")
  expect(cells.getByText("Online").textContent).toBe("Online")
  const other = screen.getByRole("link", { name: "db-1" }).closest("tr")
  if (other === null) throw new Error("no row")
  expect(within(other).getByText("Offline").textContent).toBe("Offline")
  within(other).getByText("Never seen")
  expect(within(other).queryByText("This controller")).toBeNull()
  expect(calls[0]?.body).toEqual({ input: {} })
})

test("marks only a host whose journal ingestion fails, with the error beside it", async () => {
  const failing: Host = {
    id: "h3", name: "cache-1", scope: "admin", isLocal: false, state: "enrolled", online: true, lastSeenAt: "2026-11-11T08:00:00Z", agentVersion: "1.0.0", protocolVersion: 1, os: "debian-12", arch: "amd64", supported: true, modules: [],
    ingestion: { ok: false, since: "2026-10-21T08:05:00Z", error: "agent unreachable" },
  }
  stubFetch({ [HOSTS]: { body: { output: { hosts: [...hosts, failing] } } } })
  renderWithProviders(<HostsPage />, TABLE)
  const row = (await screen.findByRole("link", { name: "cache-1" })).closest("tr")
  if (row === null) throw new Error("no row")
  within(row).getByText("Journal ingestion failing")
  await userEvent.click(within(row).getByRole("button", { name: "Why journal ingestion fails" }))
  expect((await screen.findAllByText("agent unreachable")).length).toBeGreaterThan(0)
  expect(screen.getAllByText("Journal ingestion failing")).toHaveLength(1)
})

test("a failed host list read offers Retry, which reads the list again", async () => {
  let calls = 0
  stubFetch({ [HOSTS]: () => (++calls === 1 ? { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the database is busy", code: "store.busy" } } : { body: { output: { hosts } } }) })
  renderWithProviders(<HostsPage />)
  await screen.findByText("the database is busy")
  await userEvent.click(screen.getByRole("button", { name: "Retry" }))
  await screen.findByRole("article", { name: "web-1" })
  expect(calls).toBe(2)
})

test("says so when there are no hosts", async () => {
  stubFetch({ [HOSTS]: { body: { output: { hosts: [] } } } })
  renderWithProviders(<HostsPage />)
  expect((await screen.findByText("No hosts yet")).textContent).toBe("No hosts yet")
})

test("a member without a host reads how to get one, not an error", async () => {
  stubFetch({ [HOSTS]: noHostYet })
  renderWithProviders(<HostsPage />, { session: memberSession() })
  await screen.findByText("An admin can give you access to hosts.")
  expect(screen.queryByRole("alert")).toBeNull()
})

test("UI-3: the table shows the platform, the enrollment state and memory as on the board", async () => {
  stubFetch({ [HOSTS]: { body: { output: { hosts: [
    makeHost({ id: "a", name: "web-1", lastSeenAt: "2026-11-11T08:00:00Z", agentVersion: "1.2.0", protocolVersion: 3, os: "debian-12", arch: "arm64" }),
    makeHost({ id: "b", name: "new-1", state: "pending", online: false, lastSeenAt: null, agentVersion: null, protocolVersion: null, os: null, arch: null }),
    makeHost({ id: "c", name: "old-1", state: "revoked", online: false, supported: false, agentVersion: "0.9.0" }),
  ] } } } })
  renderWithProviders(<HostsPage />, TABLE)
  const row = async (name: string) => {
    const tr = (await screen.findByRole("link", { name })).closest("tr")
    if (tr === null) throw new Error("no row")
    return within(tr)
  }
  const web = await row("web-1")
  web.getByText("debian-12 · arm64")
  expect(web.queryByText("Pending")).toBeNull()
  const fresh = await row("new-1")
  fresh.getByText("Pending")
  expect(fresh.getAllByText("—")).toHaveLength(2)
  const old = await row("old-1")
  old.getByText("Revoked")
  old.getByText("Unsupported")
  expect(screen.getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Host", "Status", "Attention", "System", "Memory"])
})

test("UX-9: a worst-case name is truncated in its cell with the full name in its title", async () => {
  const name = `web-${"x".repeat(59)}`
  stubFetch({ [HOSTS]: { body: { output: { hosts: [makeHost({ name })] } } } })
  renderWithProviders(<HostsPage />, TABLE)
  const link = await screen.findByRole("link", { name })
  expect(link.className).toContain("truncate")
  expect(link.getAttribute("title")).toBe(name)
})

test("UX-12: the table stands as cards where its frame is narrow", async () => {
  stubFetch({ [HOSTS]: { body: { output: { hosts: [makeHost()] } } } })
  renderWithProviders(<HostsPage />, TABLE)
  const table = await screen.findByRole("table")
  expect(table.closest(`.${CSS.escape(STACKED_FRAME)}`)).not.toBeNull()
  expect(within(table).getAllByRole("cell").map((c) => c.getAttribute("data-label"))).toEqual([null, "Status", "Attention", "System", null])
})

const GiB = 2 ** 30
const SUMMARY = (id: string) => `GET /api/v1/hosts/${id}/resources/hostinfo/summary`

test("A11: a card per host with online state, memory and disk bars; the table toggle lives in the URL", async () => {
  stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [makeHost({ id: "h1", name: "web-1", modules: [{ id: "docker", version: 1, enabled: true, available: false, reason: null, checkedAt: null }] }), makeHost({ id: "h2", name: "db-1", online: false, lastSeenAt: "2026-11-19T10:00:00Z" })] } } },
    "GET /api/v1/hosts/h1/resources/hostinfo/summary": { body: { cpu: { model: "QEMU", logicalCount: 4 }, memory: { totalBytes: 8 * GiB, availableBytes: 2 * GiB }, rootFs: { totalBytes: 100 * GiB, availableBytes: 59 * GiB }, swap: { totalBytes: 0, freeBytes: 0 }, load: { one: 1.2, five: 1, fifteen: 0.8 }, uptimeSeconds: 90000, bootTime: "2026-11-18T11:00:00Z" } },
  })
  renderWithProviders(<HostsPage />, { path: "/" })
  const card = within(await screen.findByRole("article", { name: "web-1" }))
  await card.findByRole("img", { name: /^Memory: 6 of 8/ })
  card.getByRole("img", { name: /^Disk: 41 of 100/ })
  within(screen.getByRole("article", { name: "db-1" })).getByText(/Last seen/)
  await userEvent.click(screen.getByRole("radio", { name: "Table" }))
  expect(screen.getByTestId("location").textContent).toContain("view=table")
})

test("UX-9: cards carry the host's state chips, link to the host and read no summary while offline", async () => {
  const calls = stubFetch({
    [HOSTS]: { body: { output: { hosts: [
      makeHost({ id: "h1", name: "web-1", scope: "admin", isLocal: true, os: "ubuntu-24.04", arch: "arm64", ingestion: { ok: false, since: "2026-10-21T08:05:00Z", error: "agent unreachable" } }),
      makeHost({ id: "h2", name: "new-1", state: "pending", online: false, lastSeenAt: null, os: null, arch: null }),
      makeHost({ id: "h3", name: "old-1", state: "revoked", online: false, supported: false, agentVersion: "0.9.0" }),
    ] } } },
    [SUMMARY("h1")]: { body: { memory: { totalBytes: 8 * GiB, availableBytes: 7.5 * GiB }, rootFs: { totalBytes: 100 * GiB, availableBytes: 99 * GiB } } },
  })
  renderWithProviders(<HostsPage />)
  const web = within(await screen.findByRole("article", { name: "web-1" }))
  web.getByText("Online")
  web.getByText("This controller")
  web.getByText("ubuntu-24.04")
  web.getByText("arm64")
  web.getByText("Journal ingestion failing")
  web.getByRole("button", { name: "Why journal ingestion fails" })
  expect(web.getByRole("link", { name: "Open web-1" }).getAttribute("href")).toBe("/hosts/h1")
  await web.findByRole("img", { name: /^Memory: 0\.5 of 8 GiB/ })
  const fresh = within(screen.getByRole("article", { name: "new-1" }))
  fresh.getByText("Pending")
  fresh.getByText("Never seen")
  const old = within(screen.getByRole("article", { name: "old-1" }))
  old.getByText("Revoked")
  old.getByText("Unsupported")
  expect(calls.filter((c) => c.path.endsWith("/hostinfo/summary")).map((c) => c.path)).toEqual(["/api/v1/hosts/h1/resources/hostinfo/summary"])
})

test("UX-9: a failed summary read shows the error icon with the reason in a tip, and a 64-character name wraps", async () => {
  const name = `web-${"x".repeat(60)}`
  stubFetch({
    [HOSTS]: { body: { output: { hosts: [makeHost({ name })] } } },
    [SUMMARY("h1")]: { status: 502, body: { type: "about:blank", title: "Bad gateway", status: 502, detail: "the agent did not answer", code: "agent.unreachable" } },
  })
  renderWithProviders(<HostsPage />)
  const card = within(await screen.findByRole("article", { name }))
  await card.findByRole("img", { name: "Host information unavailable" })
  card.getByText("Usage unavailable")
  await userEvent.click(card.getByRole("button", { name: "Why unavailable" }))
  expect((await screen.findAllByText("the agent did not answer")).length).toBeGreaterThan(0)
  expect(card.getByText(name).className).toContain("break-all")
  expect(card.queryByRole("img", { name: /^Memory/ })).toBeNull()
})

test("A51: 50 slow hosts render frames at once, keep 6 reads in flight, and time out to an error icon at 5 s", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let inFlight = 0, peak = 0
  const items = Array.from({ length: 50 }, (_, i) => makeHost({ id: `h${i}`, name: `host-${i}` }))
  const routes: Record<string, StubHandler> = { "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: items } } } }
  for (const h of items) routes[`GET /api/v1/hosts/${h.id}/resources/hostinfo/summary`] = async () => { inFlight++; peak = Math.max(peak, inFlight); await new Promise((r) => setTimeout(r, 8000)); inFlight--; return { body: {} } }
  stubFetch(routes)
  renderWithProviders(<HostsPage />, { path: "/" })
  expect(await screen.findAllByRole("article")).toHaveLength(50)
  await vi.advanceTimersByTimeAsync(4900)
  expect(peak).toBeLessThanOrEqual(6)
  await vi.advanceTimersByTimeAsync(200)
  expect(screen.getAllByRole("img", { name: /Host information unavailable/ }).length).toBeGreaterThanOrEqual(6)
  vi.useRealTimers()
})

const module = (id: string) => ({ id, version: 1, enabled: true, available: true, reason: null, checkedAt: null })
const RULES = "POST /api/v1/actions/metrics.alert.list/v1/read"
const MONITORS = "POST /api/v1/actions/monitors.alert.list/v1/read"
const REPORTS = "POST /api/v1/actions/baseline.report.list/v1/read"
const NO_COUNTS = { critical: 0, high: 0, medium: 0, low: 0, accepted: 0, unknown: 0, passed: 0, notApplicable: 0 }
const checked = (hostId: string, over = {}) => ({ hostId, hostName: hostId, state: "checked", counts: NO_COUNTS, ...over })
const reports = (...hosts: unknown[]) => ({ [REPORTS]: { body: { output: { hosts } } } })
const quiet = { [RULES]: { body: { output: { alerts: [] } } }, [MONITORS]: { body: { output: { alerts: [] } } }, ...reports(checked("h1")) }

test("a card names what needs attention, the errors first, and leads to it", async () => {
  const alert = { ruleId: "r1", ruleName: "Disk almost full", metric: "disk", severity: "critical", hostId: "h1", hostName: "web-1", subject: "/srv", since: "2026-11-11T08:00:00Z", value: 97 }
  const down = { kind: "down", monitorId: "m1", title: "Shop is down", detail: "", severity: "critical", hostId: "", hostName: "", state: "firing", since: "2026-11-11T08:00:00Z", monitors: 1 }
  const calls = stubFetch({
    [HOSTS]: { body: { output: { hosts: [makeHost({ id: "h1", name: "web-1", modules: ["system", "docker", "backups", "jobs"].map(module) }), makeHost({ id: "h2", name: "web-2", modules: [] })] } } },
    [RULES]: { body: { output: { alerts: [{ ...alert, state: "firing" }, { ...alert, ruleName: "Busy", state: "resolved" }] } } },
    [MONITORS]: { body: { output: { alerts: [down] } } },
    ...reports(checked("h1", { counts: { ...NO_COUNTS, high: 3, medium: 4, passed: 9 } }), checked("h2")),
    "GET /api/v1/hosts/h1/resources/system/docker": { body: { running: true } },
    "GET /api/v1/hosts/h1/resources/system/updates": { body: { upgradable: [{ name: "a", security: true }, { name: "b", security: false }] } },
    "GET /api/v1/hosts/h1/resources/docker/containers": { body: { containers: [{ id: "c1", name: "shop", state: "running", health: "unhealthy" }, { id: "c2", name: "db", state: "running", health: "healthy" }] } },
    "POST /api/v1/hosts/h1/actions/backups.plan.list/v1/read": { body: { output: { plans: [{ slug: "nightly", enabled: true, running: false, lastRunState: "failed" }, { slug: "off", enabled: false, running: false, lastRunState: "failed" }] } } },
    "POST /api/v1/hosts/h1/actions/jobs.job.list/v1/read": { body: { output: { jobs: [{ slug: "a", enabled: true, running: false, lastResult: "exit-code" }, { slug: "b", enabled: true, running: false, lastResult: "timeout" }, { slug: "c", enabled: true, running: false, lastResult: "success" }] } } },
  })
  renderWithProviders(<HostsPage />)
  const card = within(await screen.findByRole("article", { name: "web-1" }))
  await waitFor(() =>
    expect(within(card.getByRole("list", { name: "Needs attention" })).getAllByRole("link").map((a) => [a.textContent, a.getAttribute("href")])).toEqual([
      ["Disk almost full on /srv", "/alerts"],
      ["Backup nightly failed", "/hosts/h1/backups"],
      ["2 jobs failed", "/hosts/h1/jobs"],
      ["1 security update", "/hosts/h1/system/updates"],
      ["3 high security findings", "/hosts/h1/baseline"],
      ["shop is unhealthy", "/hosts/h1/docker/containers/c1"],
    ]),
  )
  // What belongs to no host stands above the cards.
  expect(screen.getByRole("link", { name: "Shop is down" }).getAttribute("href")).toBe("/monitors/m1")
  await within(screen.getByRole("article", { name: "web-2" })).findByText("Nothing needs attention")
  // Two hosts, and one answer each for what the controller knows of all.
  expect(calls.filter((c) => /metrics\.alert|monitors\.alert|baseline/.test(c.path))).toHaveLength(3)
})

test("a host whose Docker is stopped is not asked for its containers, which would start it", async () => {
  const calls = stubFetch({
    ...quiet,
    [HOSTS]: { body: { output: { hosts: [makeHost({ modules: ["system", "docker"].map(module) })] } } },
    "GET /api/v1/hosts/h1/resources/system/docker": { body: { running: false } },
    "GET /api/v1/hosts/h1/resources/system/updates": { body: { upgradable: [] } },
  })
  renderWithProviders(<HostsPage />)
  expect((await screen.findByRole("link", { name: "Docker is not running" })).getAttribute("href")).toBe("/hosts/h1/docker")
  expect(screen.queryByText("Nothing needs attention")).toBeNull()
  expect(calls.some((c) => c.path.endsWith("/docker/containers"))).toBe(false)
})

test.each([
  ["whose Docker does not say whether it runs", ["system", "docker"]],
  ["without the module that would know", ["docker"]],
])("a host %s is not asked for its containers either, and says so", async (_, modules) => {
  const calls = stubFetch({
    ...quiet,
    [HOSTS]: { body: { output: { hosts: [makeHost({ modules: modules.map(module) })] } } },
    "GET /api/v1/hosts/h1/resources/system/docker": { body: { state: "distro" } },
    "GET /api/v1/hosts/h1/resources/system/updates": { body: { upgradable: [] } },
  })
  renderWithProviders(<HostsPage />)
  await screen.findByText("Could not check: containers")
  expect(calls.some((c) => c.path.endsWith("/docker/containers"))).toBe(false)
})

test("all is not called well while something could not be asked for, which can be tried again", async () => {
  let jobs: StubResponse = { status: 500, body: null }
  stubFetch({ ...quiet, [HOSTS]: { body: { output: { hosts: [makeHost({ modules: [module("jobs")] })] } } }, "POST /api/v1/hosts/h1/actions/jobs.job.list/v1/read": () => jobs })
  renderWithProviders(<HostsPage />)
  await screen.findByText("Could not check: jobs")
  expect(screen.queryByText("Nothing needs attention")).toBeNull()
  jobs = { body: { output: { jobs: [] } } }
  await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }))
  await screen.findByText("Nothing needs attention")
})

test("a module that is on and does not work is something that could not be asked", async () => {
  const broken = (id: string) => ({ ...module(id), available: false, reason: "the daemon does not answer" })
  stubFetch({ ...quiet, [HOSTS]: { body: { output: { hosts: [makeHost({ modules: ["docker", "backups", "jobs", "system"].map(broken) })] } } } })
  renderWithProviders(<HostsPage />)
  await screen.findByText("Could not check: updates, containers, backups, jobs")
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull()
})

test("a host without a Docker needs none", async () => {
  stubFetch({
    ...quiet,
    [HOSTS]: { body: { output: { hosts: [makeHost({ modules: [module("system"), { ...module("docker"), available: false, reason: "docker: the Docker socket /var/run/docker.sock is missing;" }] })] } } },
    "GET /api/v1/hosts/h1/resources/system/docker": { body: { state: "absent" } },
    "GET /api/v1/hosts/h1/resources/system/updates": { body: { upgradable: [] } },
  })
  renderWithProviders(<HostsPage />)
  await screen.findByText("Nothing needs attention")
})

test.each([
  ["never", "Security never checked"],
  ["failed", "Security check failed"],
  ["old_agent", "Could not check: security findings"],
  ["pending", "Could not check: security findings"],
  [undefined, "Could not check: security findings"],
  ["off", "Nothing needs attention"],
])("a host whose security report is %s says so", async (state, said) => {
  stubFetch({ ...quiet, ...(state === undefined ? reports() : reports(checked("h1", { state }))), [HOSTS]: { body: { output: { hosts: [makeHost({ modules: [] })] } } } })
  renderWithProviders(<HostsPage />)
  await screen.findByText(said)
})

test.each<[Partial<Host>]>([[{ supported: false }], [{ ingestion: { ok: false, since: "2026-10-21T08:00:00Z", error: "gap" } }]])("a host marked with %j is not called well", async (over) => {
  stubFetch({ ...quiet, [HOSTS]: { body: { output: { hosts: [makeHost({ modules: [], ...over })] } } } })
  renderWithProviders(<HostsPage />)
  const card = within(await screen.findByRole("article"))
  await waitFor(() => expect(card.queryByText("Checking what needs attention")).toBeNull())
  expect(card.queryByText("Nothing needs attention")).toBeNull()
})
