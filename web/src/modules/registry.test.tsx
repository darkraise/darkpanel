/// <reference types="node" />
import { readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import { Fragment, Suspense, type ComponentType } from "react"
import { screen, waitFor, within } from "@testing-library/react"
import { Route, Routes } from "react-router"
import { describe, expect, test } from "vitest"
import type { Host, ModuleState, Scope, Session } from "@/api/types"
import { HostPage } from "@/pages/host"
import { adminSession, makeHost, memberSession, renderWithProviders, stubFetch } from "@/test/utils"
import { MISSING } from "@/test/missing-programs"
import { hostTabs, moduleFace, moduleRegistry, moduleView } from "./registry"
import type { ContainerRef } from "./types"

const regContainer: ContainerRef = { hostId: "h1", containerId: "c1", name: "web", ports: [] }

// regComponents lists every lazy component of the registry, named.
function regComponents(): Array<[string, ComponentType]> {
  const out: Array<[string, ComponentType]> = []
  for (const entry of moduleRegistry) {
    const { routes: Routes, global, hostCreate } = entry
    if (Routes !== undefined) out.push([`${entry.id} routes`, () => <Routes hostId="h1" />])
    if (global !== undefined) out.push([`${entry.id} global page`, () => <global.routes />])
    if (hostCreate !== undefined) out.push([`${entry.id} host-create`, () => <hostCreate.render value={{}} onChange={() => {}} />])
    for (const action of entry.containerActions ?? []) {
      out.push([`${action.id} container action`, () => <action.render container={regContainer} onDone={() => {}} />])
    }
  }
  return out
}

describe("module registry", () => {
  // One Suspense boundary for all of them: each boundary waits out React's
  // fallback throttle once.
  test("every lazy component of the registry loads", async () => {
    stubFetch({})
    renderWithProviders(
      <Suspense fallback={<p>Loading the components</p>}>
        {regComponents().map(([name, Component]) => (
          <Fragment key={name}>
            <Component />
          </Fragment>
        ))}
      </Suspense>,
    )
    // Every module chunk loads lazily, which takes seconds on a slow CI runner.
    await waitFor(() => expect(screen.queryByText("Loading the components")).toBeNull(), { timeout: 10_000 })
  }, 15_000)

  test("every module of the binary has a name and an icon of its own", () => {
    const compiled = readFileSync(path.join(path.dirname(fileURLToPath(import.meta.url)), "../../../internal/modules/modules.go"), "utf8")
    const ids = [...compiled.matchAll(/"github\.com\/darkraise\/darkpanel\/internal\/modules\/([a-z0-9]+)"/g)].map((m) => m[1]!)
    expect(ids).toContain("hostinfo")
    const unknown = moduleFace("no-such-module")
    expect(unknown.label).toBe("no-such-module")
    expect(ids.filter((id) => moduleFace(id).icon === unknown.icon || moduleFace(id).label === id)).toEqual([])
    expect(new Set(ids.map((id) => moduleFace(id).icon)).size).toBe(ids.length)
  })

  test("registers the extension points the modules' pages need", () => {
    const globals = moduleRegistry.flatMap((e) => (e.global === undefined ? [] : [e.global.path]))
    expect(globals).toEqual(["tailnet", "derp", "headscale", "wireguard", "cloudflare"])
    const actions = moduleRegistry.flatMap((e) => (e.containerActions ?? []).map((a) => a.id))
    expect(actions).toEqual(["firewall.allow", "firewall.deny", "npm.expose", "cloudflare.expose"])
    expect(moduleRegistry.flatMap((e) => (e.hostCreate === undefined ? [] : [e.hostCreate.id]))).toEqual(["tailnet.join"])
    expect(moduleRegistry.filter((e) => e.routes === undefined && e.global === undefined)).toEqual([])
  })
})

// m11Host runs the six M11 modules, console and jobs off as they ship.
function m11Host(scope: Scope): Host {
  const state = (id: string, enabled = true) => ({ id, version: 1, enabled, available: true, reason: null, checkedAt: "2026-11-11T08:00:00Z" })
  return makeHost({
    scope,
    modules: [state("services"), state("users"), state("fail2ban"), state("console", false), state("jobs", false), state("tuning")],
  })
}

const READ_TABS = ["Services", "Users and SSH", "Intrusion prevention", "Jobs", "Tuning"]

describe("M11 tabs by role", () => {
  test.each<[string, Scope, Session]>([
    ["a viewer", "read", memberSession()],
    ["an operator", "operate", memberSession()],
    ["an admin", "admin", adminSession],
  ])("%s sees the tabs of their role", (who, scope, session) => {
    const tabs = hostTabs(moduleRegistry, m11Host(scope), session).map((e) => e.label)
    expect(tabs).toEqual(who === "an admin" ? ["Services", "Users and SSH", "Intrusion prevention", "Console", "Jobs", "Tuning"] : READ_TABS)
  })

  test("a module turned off has a tab only when it says what turning it on allows", () => {
    const host = m11Host("admin")
    host.modules = host.modules.map((m) => (m.id === "services" ? { ...m, enabled: false } : m))
    expect(hostTabs(moduleRegistry, host, adminSession).map((e) => e.id)).toEqual(["users", "fail2ban", "console", "jobs", "tuning"])
    expect(moduleView(moduleRegistry, host, "services")).toEqual({ kind: "not-enabled" })
    expect(moduleView(moduleRegistry, host, "jobs").kind).toBe("off")
  })

  // The controller lists the modules that a host's agent does not have as well, with
  // this reason, and what else it says of them depends on how that came about.
  const hosts = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../internal/controller/coreactions/hosts.go")
  const reason = /const ReasonNotReported = "(.+)"/.exec(readFileSync(hosts, "utf8"))![1]!
  const at = "2026-12-22T08:00:00Z"
  test.each<[string, Pick<ModuleState, "enabled" | "checkedAt">, other: string]>([
    ["that the agent never told of", { enabled: false, checkedAt: null }, "not-enabled"],
    ["that the agent had until it was put back to an older version", { enabled: true, checkedAt: at }, "unavailable"],
    ["that was turned off where the agent does not have it", { enabled: false, checkedAt: at }, "not-enabled"],
  ])("a module %s has no tab and no Enable", async (_, state, other) => {
    const host = makeHost({ modules: ["baseline", "system", "console", "jobs"].map((id) => ({ id, version: 1, available: false, reason, ...state })) })
    expect(hostTabs(moduleRegistry, host, adminSession)).toEqual([])
    expect(["baseline", "system", "console", "jobs"].map((id) => moduleView(moduleRegistry, host, id).kind)).toEqual(["unreported", "unreported", other, other])
    expect(moduleView(moduleRegistry, { ...host, state: "pending", agentVersion: null }, "baseline").kind).toBe(other)
    stubFetch({ "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [host] } } } })
    renderWithProviders(
      <Routes>
        <Route path="/hosts/:hostId/:moduleId/*" element={<HostPage />} />
      </Routes>,
      { path: "/hosts/h1/baseline" },
    )
    expect(await screen.findByText("This host's agent is too old for the security check")).toBeTruthy()
    expect(screen.getByRole("link", { name: "Open the overview" }).getAttribute("href")).toBe("/hosts/h1")
    expect(screen.queryByRole("button", { name: "Enable" })).toBeNull()
  })

  test.each<[string, string, Scope, Session, boolean]>([
    ["console for an admin", "console", "admin", adminSession, true],
    ["jobs for an admin", "jobs", "admin", adminSession, true],
    ["jobs for a viewer", "jobs", "read", memberSession(), false],
    ["jobs for an operator", "jobs", "operate", memberSession(), false],
  ])("a module off on the host shows Off on this host: %s", async (_name, id, scope, session, enable) => {
    stubFetch({ "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [m11Host(scope)] } } } })
    renderWithProviders(
      <Routes>
        <Route path="/hosts/:hostId/:moduleId/*" element={<HostPage />} />
      </Routes>,
      { path: `/hosts/h1/${id}`, session },
    )
    const off = await screen.findByTestId("state-off")
    expect(within(off).getByText("Off on this host")).toBeTruthy()
    const entry = moduleRegistry.find((e) => e.id === id)
    expect(within(off).getByText(entry?.off?.allows ?? "")).toBeTruthy()
    expect(within(off).queryByRole("button", { name: "Enable" }) !== null).toBe(enable)
  })

  test("a member never reaches the console, even by its address", async () => {
    stubFetch({ "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [m11Host("operate")] } } } })
    renderWithProviders(
      <Routes>
        <Route path="/hosts/:hostId/:moduleId/*" element={<HostPage />} />
      </Routes>,
      { path: "/hosts/h1/console", session: memberSession() },
    )
    expect(await screen.findByText("Only admins can see this page.")).toBeTruthy()
    expect(screen.queryByTestId("state-off")).toBeNull()
    expect(screen.queryByRole("link", { name: "Console" })).toBeNull()
  })
})

describe.each([
  ["Databases", "databases", "Database instances run as containers on this host."],
  ["Stacks", "stacks", "Stacks run as Compose projects on this host."],
])("%s without Docker", (_tab, id, description) => {
  test.each<[string, Scope, Session]>([
    ["a viewer", "read", memberSession()],
    ["an operator", "operate", memberSession()],
    ["an admin", "admin", adminSession],
  ])("%s reads what is missing and is offered no action", async (_, scope, session) => {
    const reason = MISSING[id as "databases" | "stacks"]
    const host = makeHost({ scope, modules: [{ id, version: 1, enabled: true, available: false, reason, checkedAt: null }] })
    const calls = stubFetch({ "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [host] } } } })
    renderWithProviders(
      <Routes>
        <Route path="/hosts/:hostId/:moduleId/*" element={<HostPage />} />
      </Routes>,
      { path: `/hosts/h1/${id}`, session },
    )
    expect(await screen.findByRole("heading", { name: `Install Docker to use ${id}` })).toBeTruthy()
    expect(screen.getByText(description)).toBeTruthy()
    expect(screen.getAllByRole("button").map((b) => b.getAttribute("aria-label"))).toEqual(["Earlier sections", "More sections", "Why Docker is unavailable"])
    expect(calls.some((c) => c.path.includes(`${id}.`))).toBe(false)
  })

  test("a host with Docker and without its Compose plugin names the plugin and the command", async () => {
    const reason = `Install the Docker Compose plugin to use ${id}: /x/docker-compose does not exist. Run on the host: sudo apt-get install --reinstall docker-compose-plugin`
    const host = makeHost({ modules: [{ id, version: 1, enabled: true, available: false, reason, checkedAt: null }] })
    stubFetch({ "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [host] } } } })
    renderWithProviders(
      <Routes>
        <Route path="/hosts/:hostId/:moduleId/*" element={<HostPage />} />
      </Routes>,
      { path: `/hosts/h1/${id}`, session: adminSession },
    )
    expect(await screen.findByRole("heading", { name: `Install the Docker Compose plugin to use ${id}` })).toBeTruthy()
    expect(screen.getByText("/x/docker-compose does not exist.")).toBeTruthy()
    expect(within(screen.getByRole("group", { name: "Run on the host" })).getByText("sudo apt-get install --reinstall docker-compose-plugin")).toBeTruthy()
  })

  test("a tab that is unavailable for another reason gives that reason and does not blame Docker", async () => {
    const reason = "Turned off on this host by its policy file"
    const host = makeHost({ modules: [{ id, version: 1, enabled: true, available: false, reason, checkedAt: null }] })
    stubFetch({ "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [host] } } } })
    renderWithProviders(
      <Routes>
        <Route path="/hosts/:hostId/:moduleId/*" element={<HostPage />} />
      </Routes>,
      { path: `/hosts/h1/${id}`, session: adminSession },
    )
    expect(await screen.findByText(reason)).toBeTruthy()
    expect(screen.queryByText(/Install Docker/)).toBeNull()
  })
})
