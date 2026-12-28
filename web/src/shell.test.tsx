import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { onlineManager, useQuery } from "@tanstack/react-query"
import { Route, Routes } from "react-router"
import { expect, test, vi } from "vitest"
import type { Host, ListenerState, Session } from "@/api/types"
import { changeQueryKey, getChange } from "@/api/client"
import { applyBrand } from "@/brand"
import { ModuleIcon } from "@/components/visual/module-icon"
import { npInstance } from "@/modules/npm/fixtures"
import { paExposure, paStatus } from "@/modules/panel/fixtures"
import type { InstancesOutput } from "@/modules/npm/types"
import { RequireSession, SessionProvider } from "@/session/session"
import { expectNoAxeViolations } from "@/test/a11y"
import { EvtSource } from "@/test/evt-source"
import { makeChange, memberSession, noHostYet, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { Shell } from "./shell"

const session: Session = {
  user: { id: "u1", username: "admin", role: "admin", allHosts: "admin", state: "active", createdAt: "2026-10-19T08:00:00Z" },
  csrfToken: "csrf-1",
  expiresAt: "2026-10-19T20:00:00Z",
  token: null,
}

const bound: ListenerState = { tailscaleBound: true, message: "Serving on Tailscale: https://100.64.0.1:8443." }
const loopbackOnly: ListenerState = { tailscaleBound: false, message: "No Tailscale address found; serving loopback only." }

function problem(status: number, code: string, detail: string): StubResponse {
  return { status, body: { type: "about:blank", title: code, status, detail, code } }
}

function renderShell(
  listeners: StubResponse,
  path = "/",
  logout: StubResponse = { status: 204 },
  hosts: Host[] = [],
  hostList: StubResponse = { body: { output: { hosts } } },
  extra: Record<string, StubHandler> = {},
  content = <p>Hosts content</p>,
) {
  const calls = stubFetch({
    "GET /api/v1/auth/session": { body: session },
    "GET /api/v1/controller/listeners": listeners,
    "POST /api/v1/auth/logout": logout,
    "POST /api/v1/actions/core.host.list/v1/read": hostList,
    ...extra,
  })
  renderWithProviders(
    <SessionProvider>
      <Routes>
        <Route path="/login" element={<p>Login page</p>} />
        <Route element={<RequireSession><Shell /></RequireSession>}>
          <Route index element={content} />
          <Route path="audit" element={<p>Audit content</p>} />
          <Route path="hosts/:hostId/*" element={<p>Host content</p>} />
        </Route>
      </Routes>
    </SessionProvider>,
    { path },
  )
  return calls
}

async function openUserMenu(user: ReturnType<typeof userEvent.setup>) {
  const trigger = screen.getAllByRole("button", { name: "Account menu" })[0]
  if (trigger === undefined) throw new Error("no user menu")
  await user.click(trigger)
}

async function logOut(user: ReturnType<typeof userEvent.setup>) {
  await openUserMenu(user)
  await user.click(await screen.findByRole("menuitem", { name: "Sign out" }))
}

test("the sidebar brand reads Darkpanel", async () => {
  renderShell({ body: bound })
  await screen.findByText("Hosts content")
  expect(screen.queryByText("Darkpanel")).toBeNull()
  act(() => applyBrand())
  expect((await screen.findAllByText("Darkpanel")).length).toBeGreaterThan(0)
})

test("the listener state is not polled, only refreshed on window focus", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    const calls = renderShell({ body: bound })
    await screen.findByText("Hosts content")
    await vi.advanceTimersByTimeAsync(61_000)
    expect(calls.filter((c) => c.method === "GET" && c.path === "/api/v1/controller/listeners")).toHaveLength(1)
  } finally {
    vi.useRealTimers()
  }
})

test("shows the navigation with the current page marked", async () => {
  renderShell({ body: bound }, "/audit")
  await screen.findByText("Audit content")
  const audit = screen.getAllByRole("link", { name: "Audit log" })[0]
  expect(audit?.getAttribute("href")).toBe("/audit")
  expect(audit?.getAttribute("aria-current")).toBe("page")
  expect(screen.getAllByRole("link", { name: "Hosts" })[0]?.getAttribute("href")).toBe("/")
  expect(screen.getAllByRole("link", { name: "API tokens" })[0]?.getAttribute("href")).toBe("/settings/tokens")
  expect(screen.getByRole("link", { name: "Rollouts" }).getAttribute("href")).toBe("/rollouts")
})

const webHost: Host = {
  id: "h1", name: "web-1", scope: "admin", isLocal: true, state: "enrolled", online: true, lastSeenAt: "2026-11-11T08:00:00Z", agentVersion: "1.0.0", protocolVersion: 1, os: "debian-12", arch: "amd64", supported: true, ingestion: null,
  modules: ["hostinfo", "firewall", "tailnet", "docker"].map((id) => ({
    id, version: 1, enabled: id !== "docker", available: true, reason: null, checkedAt: null,
  })),
}

test("the sidebar lists each host with the pages of its enabled modules", async () => {
  renderShell({ body: bound }, "/hosts/h1/hostinfo", { status: 204 }, [webHost])
  await screen.findByText("Host content")
  const hostLink = (await screen.findAllByRole("link", { name: "web-1" }))[0]
  expect(hostLink?.getAttribute("href")).toBe("/hosts/h1")
  expect(screen.getAllByRole("link", { name: "Host information" })[0]?.getAttribute("href")).toBe("/hosts/h1/hostinfo")
  expect(screen.getAllByRole("link", { name: "Firewall" })[0]?.getAttribute("href")).toBe("/hosts/h1/firewall")
  expect(screen.queryByRole("link", { name: "Docker" })).toBeNull()
  expect(screen.getAllByRole("link", { name: "Tailnet" }).map((l) => l.getAttribute("href"))).toEqual(["/tailnet"])
})

test("the global pages have their own sidebar group", async () => {
  renderShell({ body: bound })
  await screen.findByText("Hosts content")
  expect(screen.getAllByText("Network").length).toBeGreaterThan(0)
  for (const [name, href] of [["Tailnet", "/tailnet"], ["DERP", "/derp"], ["Cloudflare", "/cloudflare"]] as const) {
    expect(screen.getAllByRole("link", { name })[0]?.getAttribute("href")).toBe(href)
  }
})

test.each([
  ["bound", bound, "Tailscale", "ok", loopbackOnly],
  ["loopback only", loopbackOnly, "Local access only", "warn", bound],
])("the footer shows the listener state as a status chip with the controller's message in a tip when %s", async (_, shown, chip, status, other) => {
  const calls = renderShell({ body: shown })
  const pill = await waitFor(() => {
    const found = screen.getAllByRole("status").find((s) => s.textContent === chip)
    if (found === undefined) throw new Error(`no ${chip} chip`)
    return found
  })
  expect(pill.querySelector("[data-status]")?.getAttribute("data-status")).toBe(status)
  expect(screen.queryByText(shown.message)).toBeNull()
  await userEvent.setup().click(screen.getAllByRole("button", { name: "Listener details" })[0] as HTMLElement)
  expect((await screen.findAllByText(shown.message)).length).toBeGreaterThan(0)
  expect(screen.queryByText(other.message)).toBeNull()
  expect(calls.some((c) => c.method === "GET" && c.path === "/api/v1/controller/listeners")).toBe(true)
})

test("the footer reports a failed listener request as a chip with the reason in a tip", async () => {
  renderShell(problem(403, "auth.forbidden", "this request needs the read scope"))
  expect((await screen.findAllByText("Listener state unavailable")).length).toBeGreaterThan(0)
  await userEvent.setup().click(screen.getAllByRole("button", { name: "Listener details" })[0] as HTMLElement)
  expect((await screen.findAllByText("this request needs the read scope")).length).toBeGreaterThan(0)
})

test("each enabled module's sidebar link carries that module's icon", async () => {
  renderShell({ body: bound }, "/hosts/h1/hostinfo", { status: 204 }, [webHost])
  await screen.findAllByRole("link", { name: "Host information" })
  const { container } = render(<>{["hostinfo", "firewall"].map((id) => <ModuleIcon key={id} module={id} />)}</>)
  for (const [id, label] of [["hostinfo", "Host information"], ["firewall", "Firewall"]] as const) {
    const icon = container.querySelector(`[data-module-icon="${id}"] svg`)?.getAttribute("class")?.split(" ").find((c) => c.startsWith("lucide-"))
    expect(icon).toBeDefined()
    expect(screen.getAllByRole("link", { name: label })[0]?.querySelector(`svg.${icon}`)).not.toBeNull()
  }
})

test("the footer reports a failed host list", async () => {
  renderShell({ body: bound }, "/", { status: 204 }, [], problem(503, "unavailable", "the database is busy"))
  expect((await screen.findAllByText("Host list unavailable: the database is busy")).length).toBeGreaterThan(0)
})

test("the footer reports no failure to a member without a host", async () => {
  const calls = renderShell({ body: bound }, "/", { status: 204 }, [], noHostYet, { "GET /api/v1/auth/session": { body: memberSession() } })
  await screen.findByText("Hosts content")
  await screen.findByText("Tailscale")
  await waitFor(() => expect(calls.some((c) => c.path.includes("core.host.list"))).toBe(true))
  await act(async () => undefined)
  expect(screen.queryByText(/^Host list unavailable/)).toBeNull()
})

test("the user menu names the user and their role", async () => {
  renderShell({ body: bound })
  await screen.findByText("Hosts content")
  await openUserMenu(userEvent.setup())
  expect((await screen.findByText("Role: admin")).textContent).toBe("Role: admin")
})

test("the drawer closes over the page chosen in it, also over the one that is open", async () => {
  const user = userEvent.setup()
  renderShell({ body: bound })
  await screen.findByText("Hosts content")
  for (const [name, shows] of [["Audit log", "Audit content"], ["Audit log", "Audit content"]] as const) {
    await user.click(screen.getByRole("button", { name: "Open menu" }))
    await user.click(within(await screen.findByRole("dialog", { name: "Navigation" })).getByRole("link", { name }))
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(screen.getByText(shows)).toBeTruthy()
  }
})

test("a page chosen in the drawer takes the focus", async () => {
  const user = userEvent.setup()
  renderShell({ body: bound })
  await screen.findByText("Hosts content")
  await user.click(screen.getByRole("button", { name: "Open menu" }))
  await user.click(within(await screen.findByRole("dialog", { name: "Navigation" })).getByRole("link", { name: "Audit log" }))
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("main")))
})

test("the search tells equal entries apart and finds a page by what is on it", async () => {
  const user = userEvent.setup()
  const modules = ["system", "wireguard", "jobs"].map((id) => ({ id, version: 1, enabled: true, available: true, reason: null, checkedAt: null }))
  renderShell({ body: bound }, "/", { status: 204 }, [{ ...webHost, modules }])
  await screen.findAllByRole("link", { name: "web-1" })
  await user.keyboard("{Control>}k{/Control}")
  const field = await screen.findByRole("combobox", { name: "Go to a page" })
  const found = () => screen.queryAllByRole("option").map((o) => [...o.querySelectorAll("span")].map((s) => s.textContent))
  for (const [text, places] of [
    ["wireguard", [["WireGuard", "web-1"], ["WireGuard", "Network"]]],
    ["web-1 wire", [["WireGuard", "web-1"]]],
    ["cron", [["Jobs", "web-1"]]],
    ["oidc", [["Sign-in", "Settings"]]],
    ["password", [["Password and code", "Your account"]]],
    ["nothing like it", []],
    ["updates", [["System", "web-1"]]],
  ] as const) {
    await user.clear(field)
    await user.type(field, text)
    expect(found()).toEqual(places)
  }
  await user.keyboard("{Enter}")
  await screen.findByText("Host content")
  expect(screen.getByTestId("location").textContent).toBe("/hosts/h1/system")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
})

test("the search opens from the top bar, which a phone has in place of the sidebar", async () => {
  renderShell({ body: bound })
  await screen.findByText("Hosts content")
  await userEvent.setup().click(within(screen.getByRole("banner")).getByRole("button", { name: "Search" }))
  expect(await screen.findByRole("dialog", { name: "Search" })).toBeTruthy()
})

test("the user menu says how the own password and code are changed, and takes the focus back", async () => {
  const user = userEvent.setup()
  renderShell({ body: bound })
  await screen.findByText("Hosts content")
  await openUserMenu(user)
  await user.click(await screen.findByRole("menuitem", { name: "Password and code" }))
  const dialog = await screen.findByRole("dialog", { name: "Password and code" })
  for (const command of ["reset-password", "reset-totp"]) expect(within(dialog).getByText(`sudo darkpanel user ${command} --username admin`)).toBeTruthy()
  await waitFor(() => expect(dialog.contains(document.activeElement)).toBe(true))
  await expectNoAxeViolations(dialog)
  await user.keyboard("{Escape}")
  await waitFor(() => expect(document.activeElement).toBe(screen.getAllByRole("button", { name: "Account menu" })[0]))
})

test("Help opens the user guide in a new tab, with the sidebar collapsed too", async () => {
  renderShell({ body: bound })
  await screen.findByText("Hosts content")
  const help = () => screen.getByRole("link", { name: /^Help/ })
  expect([help().getAttribute("href"), help().getAttribute("target"), help().getAttribute("rel")]).toEqual(["https://github.com/darkraise/darkpanel/blob/main/docs/user/README.md", "_blank", "noopener"])
  await userEvent.setup().click(screen.getByRole("button", { name: "Collapse sidebar" }))
  expect(help().textContent).toBe("Help, the user guide in a new tab")
})

test("with the sidebar collapsed the listener state is an icon with everything in its tip", async () => {
  const user = userEvent.setup()
  renderShell({ body: loopbackOnly })
  await screen.findByText("Local access only")
  await user.click(screen.getByRole("button", { name: "Collapse sidebar" }))
  expect(screen.queryByText("Local access only")).toBeNull()
  await user.click(screen.getByRole("button", { name: "Local access only" }))
  expect((await screen.findAllByText(loopbackOnly.message)).length).toBeGreaterThan(0)
  expect(screen.getAllByText(/^Only the server itself can open Darkpanel/).length).toBeGreaterThan(0)
})

test("a controller that also listens elsewhere is not called local", async () => {
  renderShell({ body: { tailscaleBound: false, message: "Tailscale listener disabled by --listen." } })
  expect(await screen.findByText("Not on Tailscale")).toBeTruthy()
})

test("logging out ends the session and returns to the login page", async () => {
  const calls = renderShell({ body: bound })
  await screen.findByText("Hosts content")
  await logOut(userEvent.setup())
  await waitFor(() => expect(screen.getByTestId("location").textContent).toBe("/login"))
  const logout = calls.find((c) => c.path === "/api/v1/auth/logout")
  expect(logout?.method).toBe("POST")
  expect(logout?.headers.get("X-CSRF-Token")).toBe("csrf-1")
})

test.each([
  ["confirmed", { status: 204 }],
  ["answered with auth.required", problem(401, "auth.required", "log in")],
])("a logout %s goes from the page straight to the login page", async (_, answer) => {
  renderShell({ body: bound }, "/audit", answer)
  await screen.findByText("Audit content")
  await logOut(userEvent.setup())
  await screen.findByText("Login page")
  expect(screen.getByTestId("locations").textContent).toBe("/audit /login")
})

test("a failed logout keeps the session and says why", async () => {
  renderShell({ body: bound }, "/", problem(500, "internal", "Internal error"))
  await screen.findByText("Hosts content")
  await logOut(userEvent.setup())
  expect((await screen.findByText("Signing out failed: Internal error")).textContent).toBe("Signing out failed: Internal error")
  expect(screen.getByText("Hosts content").textContent).toBe("Hosts content")
  expect(screen.getByTestId("location").textContent).toBe("/")
})

test("the signed-in shell keeps one event stream open while it is mounted", async () => {
  renderShell({ body: bound })
  await screen.findByText("Hosts content")
  expect(EvtSource.instances.map((s) => s.url)).toEqual(["/api/v1/events"])
  expect(EvtSource.instances[0]?.closed).toBe(false)
  cleanup()
  expect(EvtSource.instances[0]?.closed).toBe(true)
})

const shExposure: InstancesOutput = {
  instances: [
    { hostId: "h1", hostName: "web-1", status: npInstance({ deployed: true, adminExposure: { hostname: "npm.example.com", proxyHostId: 4, certificateId: 5 } }) },
    { hostId: "h2", hostName: "web-2", status: npInstance({ deployed: true }) },
  ],
  unreadable: [],
}

test("every page shows the admin-exposure banner above its content", async () => {
  renderShell({ body: bound }, "/audit", { status: 204 }, [], undefined, {
    "POST /api/v1/actions/npm.instance.list/v1/read": { body: { output: shExposure } },
  })
  const banner = await screen.findByText("The NPM admin interface of web-1 is exposed at https://npm.example.com.")
  const content = await screen.findByText("Audit content")
  expect(banner.compareDocumentPosition(content) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  expect(screen.getByRole("link", { name: "Open Nginx Proxy Manager on web-1" }).getAttribute("href")).toBe("/hosts/h1/npm")
  expect(screen.queryByText(/web-2/)).toBeNull()
})

test("every page shows the panel-exposure banner above its content, linking to the controller host's panel page", async () => {
  renderShell({ body: bound }, "/audit", { status: 204 }, [], undefined, {
    "POST /api/v1/actions/panel.exposure.status/v1/read": { body: { output: paStatus(paExposure({ hostId: "h1" })) } },
  })
  const banner = await screen.findByText("Panel exposed via npm at panel.example.org")
  const content = await screen.findByText("Audit content")
  expect(banner.compareDocumentPosition(content) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  expect(screen.getByRole("link", { name: "Remove the panel exposure" }).getAttribute("href")).toBe("/hosts/h1/panel")
})

test.each([
  ["the controller is gone", 502, "bad_gateway", /^No connection to the controller since /],
  ["too many tabs are open", 429, "request.rate_limited", /^This tab gets no live updates/],
])("a page whose live updates have ended says so after some seconds: %s", async (_, status, code, text) => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    renderShell({ body: bound }, "/", undefined, [], undefined, { "GET /api/v1/events": problem(status, code, code) })
    await screen.findByText("Hosts content")
    act(() => EvtSource.instances[EvtSource.instances.length - 1]?.fail())
    await vi.advanceTimersByTimeAsync(5_000)
    expect(screen.queryByText(text)).toBeNull()
    await vi.advanceTimersByTimeAsync(6_000)
    expect(await screen.findByText(text)).toBeTruthy()
    act(() => void EvtSource.instances[EvtSource.instances.length - 1]?.dispatchEvent(new Event("open")))
    await waitFor(() => expect(screen.queryByText(text)).toBeNull())
  } finally {
    vi.useRealTimers()
  }
})

test("a running change ends on the page also in a tab that gets no live updates", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let state = "applying"
  const change = () => makeChange("docker.compose.restart", null, { state })
  function Running() {
    const { data } = useQuery({ queryKey: changeQueryKey("c1"), queryFn: () => getChange("c1"), staleTime: Infinity })
    return <p>{`State ${data?.state}`}</p>
  }
  try {
    renderShell({ body: bound }, "/", undefined, [], undefined, { "GET /api/v1/changes/c1": () => ({ body: change() }) }, <Running />)
    await screen.findByText("State applying")
    act(() => EvtSource.instances[EvtSource.instances.length - 1]?.fail())
    state = "completed"
    await vi.advanceTimersByTimeAsync(4_000)
    expect(await screen.findByText("State completed")).toBeTruthy()
  } finally {
    vi.useRealTimers()
  }
})

test.each([
  ["the controller's host does not answer", true],
  ["the browser itself is offline", false],
])("the lost connection is said without waiting for an answer: %s", async (_, online) => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    renderShell({ body: bound }, "/", undefined, [], undefined, { "GET /api/v1/events": () => new Promise<StubResponse>(() => {}) })
    await screen.findByText("Hosts content")
    act(() => onlineManager.setOnline(online))
    act(() => EvtSource.instances[EvtSource.instances.length - 1]?.fail())
    await vi.advanceTimersByTimeAsync(11_000)
    expect(await screen.findByText(/^No connection to the controller since /)).toBeTruthy()
  } finally {
    onlineManager.setOnline(true)
    vi.useRealTimers()
  }
})
