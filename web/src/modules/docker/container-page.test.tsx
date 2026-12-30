import { cleanup, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { expect, test, vi } from "vitest"
import { axe } from "vitest-axe"
import type { Host, ModuleState, Scope } from "@/api/types"
import type { ExposureRow, ExposureView } from "@/modules/firewall/types"
import { renderWithProviders, stubFetch, type FetchCall, type StubHandler, type StubResponse } from "@/test/utils"
import { dkContainer, dkDetail } from "./fixtures"
import DockerRoutes from "./routes"
import type { ContainerDetail } from "./types"

// The registry is replaced by three entries so the page's slot logic is
// tested without the real modules: alpha is enabled on the host, beta is
// listed but disabled, gamma is not listed at all.
vi.mock("@/modules/registry", async () => {
  const { lazy } = await import("react")
  const { Server } = await import("lucide-react")
  const entry = (id: string) => ({
    id,
    label: id.toUpperCase(),
    icon: Server,
    containerActions: [
      {
        id: `${id}.probe`,
        label: `${id} probe`,
        render: lazy(async () => ({
          default: ({ container, onDone }: { container: unknown; onDone: () => void }) => (
            <div>
              <output aria-label={`${id} container`}>{JSON.stringify(container)}</output>
              <button type="button" onClick={onDone}>{`${id} done`}</button>
            </div>
          ),
        })),
      },
    ],
  })
  return { moduleRegistry: [entry("alpha"), entry("beta"), entry("gamma")] }
})
vi.mock("./logs-panel", () => ({
  LogsPanel: ({ hostId, containerId, gone, onEnd }: { hostId: string; containerId: string; gone: boolean; onEnd: () => void }) => (
    <>
      <p>{`${gone ? "last logs" : "logs"} of ${containerId} on ${hostId}`}</p>
      <button type="button" onClick={onEnd}>
        end the log
      </button>
    </>
  ),
}))
vi.mock("./stats-panel", () => ({
  StatsPanel: ({ hostId, containerId }: { hostId: string; containerId: string }) => <p>{`stats of ${containerId} on ${hostId}`}</p>,
}))

const CP_HOSTS = "POST /api/v1/actions/core.host.list/v1/read"
const CP_INSPECT = "POST /api/v1/hosts/h1/actions/docker.container.inspect/v1/read"
const CP_EXPOSURE = "GET /api/v1/hosts/h1/resources/firewall/exposure"

function cpState(id: string, enabled: boolean, available = true, reason: string | null = null): ModuleState {
  return { id, version: 1, enabled, available, reason, checkedAt: null }
}

const cpFirewallOk = cpState("firewall", true)

function cpHost(firewall: ModuleState | null = cpFirewallOk): Host {
  const modules = [cpState("docker", true), cpState("alpha", true), cpState("beta", false)]
  if (firewall !== null) modules.push(firewall)
  return { id: "h1", name: "web-1", scope: "admin", isLocal: true, state: "enrolled", online: true, lastSeenAt: "2026-11-11T08:00:00Z", agentVersion: "1.0.0", protocolVersion: 1, os: "debian-12", arch: "amd64", supported: true, modules, ingestion: null }
}

function cpRow(over: Partial<ExposureRow> & { name: string; port: number }): ExposureRow {
  const { name, port, ...rest } = over
  return {
    proto: "tcp",
    addr: "0.0.0.0",
    port,
    family: "v4",
    container: { name, binding: { selector: name, hostPort: port, proto: "tcp" }, containerPort: 80, proxied: false },
    classes: [{ class: "internet", verdict: "open" }],
    ...rest,
  }
}

const cpDetail = (over: Partial<ContainerDetail> = {}) =>
  dkDetail({
    id: "c1",
    name: "/web",
    image: "nginx:1.27",
    state: "running",
    running: true,
    exitCode: 0,
    env: [{ name: "API_KEY", value: "[redacted]" }],
    mounts: [{ type: "bind", source: "/srv/web", destination: "/usr/share/nginx/html", rw: false }],
    networks: [{ network: "bridge", networkId: "n1", container: "web", ipv4: "172.17.0.2" }],
    ports: [
      { ip: "0.0.0.0", privatePort: 80, publicPort: 8080, proto: "tcp" },
      { ip: "::", privatePort: 80, publicPort: 8080, proto: "tcp" },
    ],
    ...over,
  })

function cpRender(opts: { detail?: StubHandler; host?: Host; hosts?: StubHandler; exposure?: StubHandler; id?: string; hostScope?: Scope } = {}) {
  const calls = stubFetch({
    [CP_HOSTS]: opts.hosts ?? { body: { output: { hosts: [opts.host ?? cpHost()] } } },
    [CP_INSPECT]: opts.detail ?? { body: { output: cpDetail() } },
    [CP_EXPOSURE]: opts.exposure ?? { body: { rows: [] } satisfies ExposureView },
  })
  const result = renderWithProviders(
    <Routes>
      <Route path="/hosts/:hostId/docker/*" element={<DockerRoutes hostId="h1" />} />
    </Routes>,
    { path: `/hosts/h1/docker/containers/${opts.id ?? "web"}`, hostScope: opts.hostScope },
  )
  return { calls, ...result }
}

const cpCalls = (calls: FetchCall[], key: string) => calls.filter((c) => `${c.method} ${c.path.split("?")[0]}` === key)

test("the page inspects the container named in the address and shows its definition", async () => {
  const { calls } = cpRender()
  expect(await screen.findByRole("heading", { name: "web" })).toBeTruthy()
  expect(cpCalls(calls, CP_INSPECT)[0]?.body).toEqual({ input: { container: "web" } })
  const inspect = screen.getByRole("region", { name: "Inspect" })
  expect(within(inspect).getByText("nginx:1.27")).toBeTruthy()
  expect(within(inspect).queryByText("API_KEY=[redacted]")).toBeNull()
  await userEvent.setup().click(within(inspect).getByRole("button", { name: "1 environment variable" }))
  expect(within(inspect).getByText("API_KEY=[redacted]")).toBeTruthy()
  expect(within(inspect).getByText("/srv/web → /usr/share/nginx/html (read-only)")).toBeTruthy()
  expect(within(inspect).getByText("bridge 172.17.0.2")).toBeTruthy()
})

test("a failing health check is named with what it printed", async () => {
  cpRender({ detail: { body: { output: cpDetail({ health: { status: "unhealthy", failingStreak: 7, exitCode: 127, output: "sh: curl: not found" } }) } } })
  expect(await screen.findByText("The last 7 health checks failed, with exit code 127. It printed:")).toBeTruthy()
  expect(screen.getByText("sh: curl: not found")).toBeTruthy()
  expect(screen.getByText("Unhealthy").closest("[data-status]")?.getAttribute("data-status")).toBe("warn")
  expect(within(screen.getByRole("region", { name: "Inspect" })).getByText("running, unhealthy")).toBeTruthy()
})

test("a running container that a restart of the host leaves down says so, with what to do", async () => {
  const down = "After a restart of the host this container stays down."
  const command = "docker update --restart unless-stopped web"
  for (const [over, note, run] of [
    [{ restartPolicy: "no" }, true, true],
    [{ restartPolicy: undefined }, true, true],
    [{ restartPolicy: "no", project: "shop" }, true, false],
    [{ restartPolicy: "unless-stopped" }, false, false],
    [{ restartPolicy: "no", owner: "databases" }, false, false],
    [{ restartPolicy: "no", running: false, state: "exited" }, false, false],
  ] as const) {
    cpRender({ detail: { body: { output: cpDetail({ project: undefined, owner: undefined, ...over }) } } })
    await screen.findByRole("region", { name: "Inspect" })
    expect(screen.queryByText(down) !== null).toBe(note)
    expect(screen.queryByText(command) !== null).toBe(run)
    expect(screen.queryByText(/^Docker refuses this for a container made with --rm/) !== null).toBe(run)
    expect(screen.queryByText(/in the Compose file, then run Up/) !== null).toBe(note && !run)
    expect(screen.queryByText(/^When the project is a stack, commit that/) !== null).toBe(note && !run)
    cleanup()
  }
})

test("ports that are configured and not published are named, with what to do", async () => {
  const unpublishedPorts = [{ privatePort: 9000, publicPort: 9000, proto: "tcp" }, { privatePort: 9001, publicPort: 9001, proto: "tcp" }]
  cpRender({ detail: { body: { output: cpDetail({ ports: [], unpublishedPorts }) } } })
  expect((await screen.findByText(/^Ports 9000\/tcp, 9001\/tcp are configured but not published/)).textContent).toContain("If so, free the ports")
  cleanup()
  cpRender({ detail: { body: { output: cpDetail({ ports: [], networks: [], unpublishedPorts }) } } })
  expect((await screen.findByText(/^Ports 9000\/tcp/)).textContent).toMatch(/has lost its network, and a restart does not bring it back\. Connect it to its network again/)
})

test("logs and statistics are given the host and the container's id, not the address segment", async () => {
  cpRender({ id: "web" })
  expect(await screen.findByText("logs of c1 on h1")).toBeTruthy()
  expect(screen.getByText("stats of c1 on h1")).toBeTruthy()
})

test("the back link leads to the Docker page of the host", async () => {
  cpRender()
  const link = await screen.findByRole("link", { name: "Docker" })
  expect(link.getAttribute("href")).toBe("/hosts/h1/docker")
})

test("a container the daemon does not know is an error with the way back", async () => {
  cpRender({ detail: { status: 404, body: { type: "about:blank", title: "Not found", status: 404, detail: "no container named web", code: "not_found" } } })
  expect((await screen.findByRole("alert")).textContent).toBe("no container named web")
  expect(screen.getByRole("link", { name: "Docker" })).toBeTruthy()
})

test("a container that is stopped, started or removed elsewhere shows it by itself", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    let answer: StubResponse = { body: { output: cpDetail() } }
    cpRender({ detail: () => answer })
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    expect(await screen.findByRole("button", { name: "Stop" })).toBeTruthy()

    answer = { body: { output: cpDetail({ state: "exited", running: false }) } }
    await user.click(screen.getByRole("button", { name: "end the log" }))
    expect(await screen.findByRole("button", { name: "Start" })).toBeTruthy()
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull()

    answer = { body: { output: cpDetail() } }
    await vi.advanceTimersByTimeAsync(31_000)
    expect(await screen.findByRole("button", { name: "Stop" })).toBeTruthy()

    await user.click(screen.getByRole("button", { name: "Stop" }))
    expect(await screen.findByRole("dialog", { name: "Stop web" })).toBeTruthy()
    answer = { status: 404, body: { type: "about:blank", title: "Not found", status: 404, detail: "no container c1", code: "not_found" } }
    await vi.advanceTimersByTimeAsync(31_000)
    expect(await screen.findByText("This container was removed. Below is what it was last.")).toBeTruthy()
    expect(screen.getByText("Removed")).toBeTruthy()
    expect(screen.getByText("last logs of c1 on h1")).toBeTruthy()
    for (const past of ["stats of c1 on h1", "Statistics", "Exposure", "State"]) expect(screen.queryByText(past)).toBeNull()
    expect(screen.getByText("alpha done").closest("[hidden]")).toBeTruthy()
    expect(screen.queryByRole("button", { name: "Restart", hidden: true })).toBeNull()
    expect(screen.getByRole("dialog", { name: "Stop web" })).toBeTruthy()
  } finally {
    vi.useRealTimers()
  }
})

test("the slot renders the actions of enabled modules only, each with a ContainerRef built from the container", async () => {
  cpRender({
    detail: {
      body: {
        output: cpDetail({
          service: "api",
          ports: [
            { ip: "0.0.0.0", privatePort: 80, publicPort: 8080, proto: "tcp" },
            { ip: "::", privatePort: 80, publicPort: 8080, proto: "tcp" },
            { ip: "127.0.0.1", privatePort: 53, publicPort: 5353, proto: "udp" },
            { privatePort: 9000, proto: "tcp" },
            { privatePort: 25, publicPort: 2525, proto: "tcp" },
          ],
        }),
      },
    },
  })
  const alpha = await screen.findByRole("region", { name: "alpha probe" })
  expect(within(alpha).getByRole("heading", { name: "alpha probe" })).toBeTruthy()
  expect(JSON.parse(within(alpha).getByLabelText("alpha container").textContent ?? "")).toEqual({
    hostId: "h1",
    containerId: "c1",
    name: "web",
    composeService: "api",
    ports: [
      { privatePort: 80, protocol: "tcp", bindings: [{ hostIp: "0.0.0.0", hostPort: 8080 }, { hostIp: "::", hostPort: 8080 }] },
      { privatePort: 53, protocol: "udp", bindings: [{ hostIp: "127.0.0.1", hostPort: 5353 }] },
      { privatePort: 25, protocol: "tcp", bindings: [{ hostIp: "0.0.0.0", hostPort: 2525 }] },
    ],
  })
  expect(screen.queryByRole("region", { name: "beta probe" })).toBeNull()
  expect(screen.queryByRole("region", { name: "gamma probe" })).toBeNull()
})

test("a container without a Compose service has no composeService in its ref", async () => {
  cpRender()
  const ref = JSON.parse((await screen.findByLabelText("alpha container")).textContent ?? "") as Record<string, unknown>
  expect("composeService" in ref).toBe(false)
})

test("an action's onDone refetches the container", async () => {
  const { calls } = cpRender()
  await userEvent.setup().click(await screen.findByRole("button", { name: "alpha done" }))
  await waitFor(() => expect(cpCalls(calls, CP_INSPECT)).toHaveLength(2))
})

test("exposure lists the firewall rows of this container's published ports only", async () => {
  const view: ExposureView = {
    rows: [
      cpRow({ name: "web", port: 8080 }),
      cpRow({ name: "web", port: 8080, addr: "::", family: "v6", classes: [{ class: "internet", verdict: "closed" }] }),
      cpRow({ name: "db", port: 8080 }),
      cpRow({ name: "web", port: 9999 }),
    ],
  }
  const { calls } = cpRender({ exposure: { body: view } })
  const list = await screen.findByRole("list", { name: "Published ports" })
  expect(within(list).getAllByRole("listitem").map((li) => li.textContent)).toEqual([
    "tcp 0.0.0.0:8080 internet: open",
    "tcp :::8080 internet: closed",
  ])
  expect(cpCalls(calls, CP_EXPOSURE)).toHaveLength(1)
})

test.each<[why: string, view: ExposureView]>([
  ["nftables table inet mine has a base chain with rules", { rows: [], unsupported: ["nftables table inet mine has a base chain with rules"] }],
  ["the Docker daemon is not reachable", { rows: [cpRow({ name: "db", port: 5432 })], dockerUnavailable: "the Docker daemon is not reachable" }],
])("ports that nobody could judge are unknown, not unreachable: %s", async (why, body) => {
  cpRender({ exposure: { body } })
  expect(await screen.findByText(`Who reaches this container's ports is unknown: ${why}`)).toBeTruthy()
  expect(screen.queryByText("The firewall reports no listening port for this container.")).toBeNull()
})

test.each([
  { name: "not listed", firewall: null, text: "The firewall module is not enabled on this host." },
  { name: "disabled", firewall: cpState("firewall", false), text: "The firewall module is not enabled on this host." },
  { name: "unavailable", firewall: cpState("firewall", true, false, "ufw is not installed"), text: "Firewall is unavailable on web-1: ufw is not installed." },
])("without a usable firewall ($name) exposure says why and asks the firewall nothing", async ({ firewall, text }) => {
  const { calls } = cpRender({ host: cpHost(firewall) })
  expect(await screen.findByText(text)).toBeTruthy()
  expect(cpCalls(calls, CP_EXPOSURE)).toHaveLength(0)
})

test("a failed read of the host's modules is shown as an error, not as a disabled firewall", async () => {
  const { calls } = cpRender({
    hosts: { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the controller is busy", code: "cloud.unavailable" } },
  })
  const alerts = await screen.findAllByText(/^The host's modules could not be read: /)
  expect(alerts).toHaveLength(2)
  expect(screen.queryByText("The firewall module is not enabled on this host.")).toBeNull()
  expect(screen.getByText("Actions")).toBeTruthy()
  expect(cpCalls(calls, CP_EXPOSURE)).toHaveLength(0)
})

test("a container that publishes nothing has no exposure to ask for", async () => {
  const { calls } = cpRender({ detail: { body: { output: cpDetail({ ports: [] }) } } })
  expect(await screen.findByText("This container publishes no ports.")).toBeTruthy()
  expect(cpCalls(calls, CP_EXPOSURE)).toHaveLength(0)
})

test("a container's name on the Docker page opens its page", async () => {
  const calls = stubFetch({
    "GET /api/v1/hosts/h1/resources/docker/containers": { body: { containers: [dkContainer({ id: "c1", name: "web", owner: undefined })] } },
    [CP_HOSTS]: { body: { output: { hosts: [cpHost()] } } },
    [CP_INSPECT]: { body: { output: cpDetail() } },
    [CP_EXPOSURE]: { body: { rows: [] } satisfies ExposureView },
  })
  renderWithProviders(
    <Routes>
      <Route path="/hosts/:hostId/docker/*" element={<DockerRoutes hostId="h1" />} />
    </Routes>,
    { path: "/hosts/h1/docker" },
  )
  const table = await screen.findByRole("table", { name: "Docker containers" })
  await userEvent.setup().click(within(table).getByRole("link", { name: "web" }))
  expect(await screen.findByRole("heading", { name: "web" })).toBeTruthy()
  expect(cpCalls(calls, CP_INSPECT)[0]?.body).toEqual({ input: { container: "c1" } })
})

test("the page has no accessibility violations", async () => {
  const { container } = cpRender({ exposure: { body: { rows: [cpRow({ name: "web", port: 8080 })] } } })
  await screen.findByRole("list", { name: "Published ports" })
  expect(await axe(container)).toHaveNoViolations()
})

test.each([
  { name: "while it has it", over: {}, text: "Uses the network of container vpn." },
  { name: "after it lost it", over: { networkLost: true }, text: "Lost the network of container vpn. Restart this container, or recreate it if that one was." },
  { name: "once that one is gone", over: { networkLost: true, networkGone: true }, text: "The container whose network it uses is gone. Recreate this one: it cannot start again." },
])("a container that uses another one's network says so $name", async ({ over, text }) => {
  cpRender({ detail: { body: { output: cpDetail({ networks: [], networkOf: "vpn", ...over }) } } })
  expect(await screen.findByText(text)).toBeTruthy()
  expect(screen.queryByText("Not attached to any network.")).toBeNull()
})

test("an unavailable module offers no action and says why once, with the host's name", async () => {
  const host = cpHost()
  host.modules = host.modules.map((m) => (m.id === "alpha" ? cpState("alpha", true, false, "alpha is not installed.") : m))
  cpRender({ host })
  expect(await screen.findByText("ALPHA is unavailable on web-1: alpha is not installed.")).toBeTruthy()
  expect(screen.queryByLabelText("alpha container")).toBeNull()
})

test("the header has what the container's state and owner leave to do", async () => {
  const buttons = () => ["Start", "Restart", "Stop"].filter((name) => screen.queryByRole("button", { name }) !== null)
  cpRender()
  await screen.findByRole("heading", { name: "web" })
  expect(buttons()).toEqual(["Restart", "Stop"])
  cleanup()
  cpRender({ detail: { body: { output: cpDetail({ running: false, state: "exited" }) } } })
  await screen.findByRole("heading", { name: "web" })
  expect(buttons()).toEqual(["Start"])
  cleanup()
  cpRender({ detail: { body: { output: cpDetail({ owner: "npm" }) } } })
  await screen.findByRole("heading", { name: "web" })
  expect(buttons()).toEqual([])
})

test.each<[Scope, boolean]>([
  ["operate", true],
  ["read", false],
])("somebody with %s on the host is told where to install UFW: %s", async (hostScope, told) => {
  cpRender({ hostScope, host: cpHost(cpState("firewall", true, false, "install UFW: ufw is missing")) })
  expect(await screen.findByText(/^UFW is not installed\./)).toBeTruthy()
  expect(screen.queryByRole("link", { name: "Install it on the Firewall page" }) !== null).toBe(told)
})
