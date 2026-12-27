import { globSync, readFileSync } from "node:fs"
import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { useNavigate } from "react-router"
import { describe, expect, test, vi } from "vitest"
import type { Host, Session } from "@/api/types"
import { renderWithProviders, stubFetch, type StubResponse } from "@/test/utils"
import { App } from "./app"

vi.mock("@/modules/console/xterm-surface", () => ({
  openXterm: () => ({ cols: 80, rows: 24, write: () => undefined, onData: () => () => undefined, onResize: () => () => undefined, fit: () => undefined, focus: () => undefined, dispose: () => undefined }),
}))

const session: Session = {
  user: { id: "u1", username: "admin", role: "admin", allHosts: "admin", state: "active", createdAt: "2026-10-19T08:00:00Z" },
  csrfToken: "csrf-1",
  expiresAt: "2026-10-19T20:00:00Z",
  token: null,
}

const host: Host = {
  id: "h1", name: "web-1", scope: "admin", isLocal: true, state: "enrolled", online: true, lastSeenAt: "2026-11-11T08:00:00Z", agentVersion: "1.0.0", protocolVersion: 1, os: "debian-12", arch: "amd64", supported: true,
  modules: [{ id: "hostinfo", version: 1, enabled: true, available: true, reason: null, checkedAt: null }],
  ingestion: null,
}

function stubServer(sessionResponse: StubResponse) {
  return stubFetch({
    "GET /api/v1/auth/session": sessionResponse,
    "GET /api/v1/controller/listeners": { body: { tailscaleBound: false, message: "No Tailscale address found; serving loopback only." } },
    "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [host] } } },
    "POST /api/v1/hosts/h1/actions/core.update.status/v1/read": { body: { output: { transactions: [] } } },
    "POST /api/v1/actions/core.audit.list/v1/read": { body: { output: { entries: [], nextBefore: null } } },
    "POST /api/v1/actions/core.token.list/v1/read": { body: { output: { tokens: [] } } },
    "GET /api/v1/changes/c1": {
      body: {
        id: "c1", hostId: null, action: "core.token.create", version: 1, class: "compensable", state: "completed", actor: "user:u1",
        createdAt: "2026-10-19T08:00:00Z", updatedAt: "2026-10-19T08:00:00Z", revertDeadline: null, output: null, error: null,
        compensatedBy: "core.token.revoke", parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null,
      },
    },
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
    "GET /api/v1/hosts/h1/resources/hostinfo/summary": {
      body: {
        hostname: "web-1", os: { id: "ubuntu", versionId: "22.04", prettyName: "Ubuntu 22.04.5 LTS" }, kernel: "5.15.0",
        arch: "amd64", uptimeSeconds: 60, bootTime: "2026-10-19T08:00:00Z", cpu: { model: "QEMU", logicalCount: 2 },
        memory: { totalBytes: 2147483648, availableBytes: 1073741824 }, swap: { totalBytes: 0, freeBytes: 0 },
        load: { one: 0, five: 0, fifteen: 0 }, rootFs: { totalBytes: 10737418240, availableBytes: 5368709120 }, darkpanelVersion: "0.1.0",
      },
    },
  })
}

const loggedOut: StubResponse = {
  status: 401,
  body: { type: "about:blank", title: "Authentication required", status: 401, detail: "log in first", code: "auth.required" },
}

const heading = (name: string) => screen.findByRole("heading", { level: 1, name })

describe("app routes", () => {
  test("without a session every page leads to the login page", async () => {
    stubServer(loggedOut)
    renderWithProviders(<App />, { path: "/settings/tokens" })
    expect((await screen.findByLabelText("Username")).getAttribute("name")).toBe("username")
    expect(screen.getByTestId("location").textContent).toBe("/login?next=%2Fsettings%2Ftokens")
  })

  test("the hosts overview is the home page and links to the host's Overview tab", async () => {
    stubServer({ body: session })
    renderWithProviders(<App />, { path: "/" })
    expect((await heading("Hosts")).textContent).toBe("Hosts")
    await userEvent.setup().click(within(await screen.findByRole("article", { name: "web-1" })).getByRole("link", { name: "Open web-1" }))
    await screen.findByRole("heading", { level: 1, name: "web-1" })
    expect(screen.getByTestId("location").textContent).toBe("/hosts/h1")
  })

  test.each([
    ["/audit", "Audit log"],
    ["/settings/tokens", "API tokens"],
    ["/changes/c1", "core.token.create/v1"],
  ])("%s shows %s", async (path, title) => {
    stubServer({ body: session })
    renderWithProviders(<App />, { path })
    expect((await heading(title)).textContent).toBe(title)
  })

  test.each([
    ["/tailnet", "Tailnet"],
    ["/derp", "DERP"],
    ["/cloudflare", "Cloudflare"],
  ])("%s mounts the %s global page inside the shell", async (path, label) => {
    stubServer({ body: session })
    renderWithProviders(<App />, { path })
    const link = (await screen.findAllByRole("link", { name: label }))[0]
    await waitFor(() => expect(screen.queryByLabelText(`Loading ${label}`)).toBeNull())
    expect(link?.getAttribute("href")).toBe(`/${path.split("/")[1] ?? ""}`)
    expect(screen.queryByText("Page not found")).toBeNull()
  })

  test("an unknown address shows page not found inside the shell", async () => {
    stubServer({ body: session })
    renderWithProviders(<App />, { path: "/nope" })
    expect(await screen.findByRole("heading", { level: 1, name: "Page not found" })).toBeTruthy()
    expect(document.title).toBe("Page not found · Darkpanel")
    expect(screen.getByRole("link", { name: "Go to Hosts" }).getAttribute("href")).toBe("/")
    expect(screen.getAllByRole("link", { name: "Hosts" }).length).toBeGreaterThan(0)
  })
})

function Back() {
  const navigate = useNavigate()
  return <button onClick={() => void navigate(-1)}>Browser back</button>
}

// The dialog that asks for a code keeps the pointer from the page behind it, but
// not the browser's Back button.
test("a code asked for on one host's page is not asked, or used, on the next one's", async () => {
  const modules = ["console"].map((id) => ({ id, version: 1, enabled: true, available: true, reason: null, checkedAt: null }))
  const refused: StubResponse = { status: 403, body: { type: "about:blank", title: "", status: 403, detail: "enter an authenticator code", code: "auth.step_up_required" } }
  const sockets: string[] = []
  vi.stubGlobal("WebSocket", class { constructor(url: string) { sockets.push(new URL(url).pathname) } close() {} })
  const calls = stubFetch({
    "GET /api/v1/auth/session": { body: session },
    "GET /api/v1/controller/listeners": { body: { tailscaleBound: true, message: "" } },
    "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [{ ...host, modules }, { ...host, id: "h2", name: "db-2", modules }] } } },
    "GET /api/v1/hosts/h1/files/list": { body: { path: "/", entries: [{ name: "data.txt", type: "file", size: 1, mode: "0644", uid: 0, gid: 0, owner: "root", group: "root", modified: "2026-12-01T00:00:00Z" }] } },
    "POST /api/v1/hosts/h1/files/delete": refused,
    ...Object.fromEntries(["h1", "h2"].map((id) => [`POST /api/v1/hosts/${id}/channels/console/terminal/ticket`, { body: { ticket: `T-${id}` } }])),
  })
  renderWithProviders(<><Back /><App /></>, { path: "/hosts/h2/console" })
  const user = userEvent.setup()
  const asked = async (what: string) => within(await screen.findByRole("dialog", { name: "Enter your authenticator code" })).findByText(what)
  await asked("Open a terminal on db-2")
  await user.keyboard("{Escape}")
  await user.click(screen.getByRole("button", { name: "web-1" }))
  await user.click(within(screen.getByRole("region", { name: "web-1" })).getByRole("link", { name: "Console" }))
  await asked("Open a terminal on web-1")
  await user.keyboard("{Escape}")
  await user.click(await screen.findByRole("tab", { name: "Files" }))
  await user.click(await screen.findByRole("button", { name: "Actions for data.txt" }))
  await user.click(await screen.findByRole("menuitem", { name: "Delete" }))
  await user.click(within(await screen.findByRole("dialog", { name: "Delete data.txt" })).getByRole("button", { name: "Delete" }))
  await asked("Delete a file on web-1")
  act(() => screen.getByText("Browser back").click())
  await heading("db-2")
  await asked("Open a terminal on db-2")
  await user.type(screen.getByLabelText("Authenticator code"), "123456")
  await user.click(screen.getByRole("button", { name: "Verify" }))
  await waitFor(() => expect(sockets).toEqual(["/api/v1/hosts/h2/channels/console/terminal"]))
  const sent = calls.map((c) => c.path).filter((p) => /ticket$|step-up$|delete$/.test(p))
  expect(sent).toEqual(["/api/v1/hosts/h1/files/delete", "/api/v1/hosts/h2/channels/console/terminal/ticket"])
})

test("A1: no 7.0 removed key or token remains", () => {
  const files = globSync("src/**/*.{ts,tsx,css}", { cwd: process.cwd() }).filter((f) => !f.endsWith("app.test.tsx")).concat(globSync("public/**/*.js", { cwd: process.cwd() }))
  const removed = [/--(destructive|success|warning)(?![-\w])/, /buttonElevation/, /elevation:\s*"medium"/, /size="md"/, /align="right"/, /\bshellStyle=/, /@fontsource-variable/]
  const hits = files.flatMap((f) => removed.filter((r) => r.test(readFileSync(f, "utf8"))).map((r) => `${f}: ${r}`))
  expect(hits).toEqual([])
  const pkg = JSON.parse(readFileSync("package.json", "utf8")) as { dependencies: Record<string, string> }
  expect(pkg.dependencies["darkraise-ui"]).toBe("7.2.3")
  expect(pkg.dependencies["recharts"]).toMatch(/^3\./)
})
