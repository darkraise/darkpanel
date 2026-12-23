import { act, cleanup, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { expect, test } from "vitest"
import { axe } from "vitest-axe"
import type { Scope } from "@/api/types"
import { makeHost, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { imagesNeverChecked, refusedDeploys } from "@/modules/m12-fixtures"
import { dkContainer, dkImage, dkNetwork, dkProject, dkVolume } from "./fixtures"
import DockerRoutes from "./routes"
import { dockerKey } from "./types"

const DP_BASE = "/api/v1/hosts/h1/resources/docker"

// dpHost answers the list of hosts with h1 and its modules.
function dpHost(modules: [id: string, enabled: boolean][]): Record<string, StubHandler> {
  const states = modules.map(([id, enabled]) => ({ id, version: 1, enabled, available: true, reason: null, checkedAt: null }))
  return { "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [makeHost({ modules: states })] } } } }
}

function dpRender(path: string, routes: Record<string, StubHandler> = {}, hostScope: Scope = "admin") {
  const calls = stubFetch({
    [`GET ${DP_BASE}/containers`]: { body: { containers: [dkContainer({ id: "c1", name: "web" })] } },
    [`GET ${DP_BASE}/images`]: { body: { images: [dkImage({ tags: ["nginx:1.27"] })] } },
    [`GET ${DP_BASE}/networks`]: { body: { networks: [] } },
    [`GET ${DP_BASE}/volumes`]: { body: { volumes: [] } },
    [`GET ${DP_BASE}/projects`]: { body: { projects: [] } },
    "POST /api/v1/hosts/h1/actions/docker.images.updates/v1/read": { body: { output: imagesNeverChecked } },
    ...routes,
  })
  const result = renderWithProviders(
    <Routes>
      <Route path="/hosts/:hostId/docker/*" element={<DockerRoutes hostId="h1" />} />
    </Routes>,
    { path, hostScope },
  )
  return { calls, ...result }
}

test("the page opens on the containers tab and lists the tabs, the sign-ins for an admin only", async () => {
  dpRender("/hosts/h1/docker", {}, "operate")
  expect((await screen.findByRole("table", { name: "Docker containers" })).tagName).toBe("TABLE")
  expect(within(screen.getByRole("tablist")).getAllByRole("tab").map((t) => t.textContent)).toEqual(["Containers", "Images", "Networks", "Volumes", "Projects"])
  expect(screen.getByRole("tab", { name: "Containers", selected: true })).toBeTruthy()
  expect(screen.queryByRole("table", { name: "Docker images" })).toBeNull()
  cleanup()
  dpRender("/hosts/h1/docker")
  expect(within(screen.getByRole("tablist", { name: "Docker" })).getAllByRole("tab").pop()!.textContent).toBe("Registries")
})

test.each<[string, Scope, string]>([
  ["images", "read", "Images"],
  ["registries", "admin", "Registries"],
  ["registries", "operate", "Containers"],
  ["nothing", "admin", "Containers"],
])("?tab=%s opens, with %s, the tab %s, and another one that is chosen stands in the address", async (tab, scope, name) => {
  dpRender(`/hosts/h1/docker?tab=${tab}&x=1`, {}, scope)
  expect(within(screen.getByRole("tablist", { name: "Docker" })).getByRole("tab", { selected: true }).textContent).toBe(name)
  await userEvent.setup().click(screen.getByRole("tab", { name: "Volumes" }))
  expect(screen.getByRole("tab", { name: "Volumes", selected: true })).toBeTruthy()
  expect(screen.getByTestId("location").textContent).toBe("/hosts/h1/docker?tab=volumes&x=1")
})

test("a refused project leads to the sign-ins on the same page, which has the focus then", async () => {
  const change = { ...refusedDeploys.default, id: "c-up", hostId: "h1", action: "docker.compose.up" }
  const up = "POST /api/v1/hosts/h1/actions/docker.compose.up/v1"
  dpRender("/hosts/h1/docker?tab=projects", {
    [`GET ${DP_BASE}/projects`]: { body: { projects: [dkProject()] } },
    "GET /api/v1/hosts/h1/modules/docker/availability": { body: { module: "docker", available: true, reason: null, actions: [] } },
    [`${up}/plan`]: { body: makePlan("docker.compose.up", { hostId: "h1" }) },
    [`${up}/apply`]: { body: change },
    "GET /api/v1/changes/c-up": { body: change },
    "POST /api/v1/hosts/h1/actions/docker.registry.list/v1/read": { body: { output: { registries: [] } } },
    ...dpHost([["docker", true]]),
  })
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Up shop" }))
  const apply = await screen.findByRole("button", { name: "Apply" })
  await waitFor(() => expect(apply.hasAttribute("disabled")).toBe(false))
  await user.click(apply)
  await user.click(await screen.findByRole("link", { name: "Registry sign-ins" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Sign in to a registry" })))
})

test.each([
  ["Containers", "containers"],
  ["Images", "images"],
  ["Networks", "networks"],
  ["Volumes", "volumes"],
  ["Projects", "projects"],
] as const)("the %s tab shows rows to come while it loads", async (tab, resource) => {
  dpRender("/hosts/h1/docker", { [`GET ${DP_BASE}/${resource}`]: () => new Promise<StubResponse>(() => {}) })
  await userEvent.setup().click(await screen.findByRole("tab", { name: tab }))
  expect((await screen.findByRole("status", { name: `Loading the ${resource}` })).children.length).toBeGreaterThan(1)
})

test("the Images tab shows the images", async () => {
  dpRender("/hosts/h1/docker")
  await userEvent.setup().click(await screen.findByRole("tab", { name: "Images" }))
  const rows = within(await screen.findByRole("table", { name: "Docker images" })).getAllByRole("row")
  expect(rows).toHaveLength(2)
  expect(screen.queryByRole("table", { name: "Docker containers" })).toBeNull()
})

test("the Networks, Volumes and Projects tabs read their resources when opened", async () => {
  const { calls } = dpRender("/hosts/h1/docker")
  const user = userEvent.setup()
  await screen.findByRole("table", { name: "Docker containers" })
  for (const [tab, resource] of [["Networks", "networks"], ["Volumes", "volumes"], ["Projects", "projects"]] as const) {
    await user.click(screen.getByRole("tab", { name: tab }))
    await waitFor(() => expect(calls.some((c) => c.method === "GET" && c.path === `${DP_BASE}/${resource}`)).toBe(true))
  }
})

test.each([
  ["Containers", "containers", dkContainer(), "table", "Docker containers"],
  ["Images", "images", dkImage(), "table", "Docker images"],
  ["Networks", "networks", dkNetwork(), "table", "Docker networks"],
  ["Volumes", "volumes", dkVolume(), "table", "Docker volumes"],
  ["Projects", "projects", dkProject(), "list", "Compose projects"],
] as const)("the %s tab says why a read failed, has Retry, and keeps the list when a later one fails", async (tab, resource, item, role, name) => {
  let fail = true
  const { client } = dpRender("/hosts/h1/docker", {
    [`GET ${DP_BASE}/${resource}`]: () => (fail ? { status: 503, body: { type: "about:blank", title: "Docker unavailable", status: 503, detail: "the Docker daemon is not reachable", code: "docker.engine_unavailable" } } : { body: { [resource]: [item] } }),
  })
  const user = userEvent.setup()
  await user.click(screen.getByRole("tab", { name: tab }))
  const error = `Couldn't load the ${tab.toLowerCase()}: the Docker daemon is not reachable`
  expect(await screen.findByText(error)).toBeTruthy()
  fail = false
  await user.click(screen.getByRole("button", { name: "Retry" }))
  const list = await screen.findByRole(role, { name })
  expect(screen.queryByText(error)).toBeNull()
  fail = true
  await act(() => client.invalidateQueries({ queryKey: dockerKey("h1", resource) }))
  expect(await screen.findByText(error)).toBeTruthy()
  expect(list.isConnected).toBe(true)
})

test.each<[string, string, Scope, (string | null)[]]>([
  ["Containers", "No containers", "admin", ["/hosts/h1/stacks"]],
  ["Containers", "No containers", "operate", []],
  ["Projects", "No Compose projects", "admin", ["/hosts/h1/stacks"]],
  ["Projects", "No Compose projects", "operate", []],
])("the empty %s tab says %s and leads %s to what makes one: %j", async (tab, text, scope, targets) => {
  dpRender("/hosts/h1/docker", { [`GET ${DP_BASE}/containers`]: { body: { containers: [] } }, ...dpHost([["docker", true], ["stacks", true]]) }, scope)
  await userEvent.setup().click(screen.getByRole("tab", { name: tab }))
  const panel = within(await screen.findByRole("tabpanel", { name: tab }))
  expect(await panel.findByText(text)).toBeTruthy()
  expect(panel.queryAllByRole("link").map((l) => l.getAttribute("href"))).toEqual(targets)
})

test.each<[string, [id: string, enabled: boolean][]]>([
  ["whose Stacks module is off", [["docker", true], ["stacks", false]]],
  ["whose agent has no Stacks module", [["docker", true]]],
])("the empty tabs of a host %s lead nowhere", async (_, modules) => {
  const { calls } = dpRender("/hosts/h1/docker", { [`GET ${DP_BASE}/containers`]: { body: { containers: [] } }, ...dpHost(modules) })
  const user = userEvent.setup()
  for (const [tab, text] of [["Containers", "No containers"], ["Projects", "No Compose projects"]] as const) {
    await user.click(screen.getByRole("tab", { name: tab }))
    const panel = within(await screen.findByRole("tabpanel", { name: tab }))
    expect(await panel.findByText(text)).toBeTruthy()
    await waitFor(() => expect(calls.some((c) => c.path.includes("core.host.list"))).toBe(true))
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
    expect(panel.queryAllByRole("link")).toHaveLength(0)
  }
})

test("an unknown subpage is answered", () => {
  dpRender("/hosts/h1/docker/nope")
  expect(screen.getByText("Page not found").textContent).toBe("Page not found")
})

test("the Docker page has no accessibility violations", async () => {
  const { container } = dpRender("/hosts/h1/docker")
  await screen.findByRole("table", { name: "Docker containers" })
  expect(await axe(container)).toHaveNoViolations()
})
