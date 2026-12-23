import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { expect, test } from "vitest"
import { axe } from "vitest-axe"
import type { Scope } from "@/api/types"
import { makeHost, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { imagesNeverChecked } from "@/modules/m12-fixtures"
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

test("the page opens on the containers tab and lists the five tabs", async () => {
  dpRender("/hosts/h1/docker")
  expect((await screen.findByRole("table", { name: "Docker containers" })).tagName).toBe("TABLE")
  expect(within(screen.getByRole("tablist")).getAllByRole("tab").map((t) => t.textContent)).toEqual(["Containers", "Images", "Networks", "Volumes", "Projects"])
  expect(screen.getByRole("tab", { name: "Containers", selected: true })).toBeTruthy()
  expect(screen.queryByRole("table", { name: "Docker images" })).toBeNull()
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
