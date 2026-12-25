import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { axe } from "vitest-axe"
import type { Scope } from "@/api/types"
import { makeHost, renderWithProviders, stubFetch, type FetchCall, type StubHandler } from "@/test/utils"
import { DockerPanel } from "./docker-panel"
import { backendLine } from "./docker-backend"
import { dockerStates, fwBackend, fwDocker, type DockerState } from "./fixtures"
import type { ContainerRule, DockerStatus, Rule } from "./types"

vi.mock("./docker-sources", () => ({
  DockerSources: ({ hostId, docker }: { hostId: string; docker: { settings: { privateSources: string[] } } }) => (
    <div data-testid="docker-sources">{`${hostId}: ${docker.settings.privateSources.join(", ")}`}</div>
  ),
}))

const DOCKER = "GET /api/v1/hosts/h1/resources/firewall/docker"

// dpDocker is a supported Docker host with the integration off; every field
// a test reads is set here, so the tests do not depend on the fixture's.
function dpDocker(over: Partial<DockerStatus> = {}): DockerStatus {
  return fwDocker({
    available: true,
    version: "29.9.1",
    driver: "iptables",
    dockerVariant: "nft",
    ufwVariant: "nft",
    rawProtection: true,
    supported: true,
    unsupported: [],
    enabled: false,
    health: "off",
    issues: [],
    foreignRules: [],
    manualRoutes: [],
    networks: [
      { name: "bridge", id: "b1", bridge: "docker0", subnets: ["172.17.0.0/16"], protected: true },
      { name: "public", id: "n2", bridge: "dppublic", subnets: ["203.0.113.0/24"], protected: false, reason: "custom bridge name with a non-private subnet" },
    ],
    settings: { privateSources: ["10.0.0.0/8", "100.64.0.0/10"], forwardExemptions: [] },
    backend: fwBackend({ pin: "none" }),
    ...over,
  })
}

function dpRender(
  docker: DockerStatus,
  routes: Record<string, StubHandler> = {},
  { ufwOn = true, ufwRules, hostScope }: { ufwOn?: boolean; ufwRules?: Rule[]; hostScope?: Scope } = {},
) {
  const plan = (call: FetchCall) => {
    const action = call.path.split("/")[6] ?? ""
    return { body: { planId: "p1", hostId: "h1", action, version: 1, inputHash: "h", diff: [{ op: "~", text: action }], guards: [], expiresAt: "2026-10-24T09:00:00Z", confirmation: null } }
  }
  const calls = stubFetch({
    [DOCKER]: { body: docker },
    "GET /api/v1/hosts/h1/modules/firewall/availability": { body: { module: "firewall", available: true, reason: null, actions: [] } },
    "POST /api/v1/hosts/h1/actions/firewall.docker.enable/v1/plan": plan,
    "POST /api/v1/hosts/h1/actions/firewall.docker.disable/v1/plan": plan,
    "POST /api/v1/hosts/h1/actions/firewall.docker.repair/v1/plan": plan,
    "POST /api/v1/hosts/h1/actions/firewall.container.remove/v1/plan": plan,
    ...routes,
  })
  return { calls, ...renderWithProviders(<DockerPanel hostId="h1" ufwOn={ufwOn} ufwRules={ufwRules} />, { hostScope }) }
}

async function dpPlanned(calls: FetchCall[], title: string): Promise<{ path: string; body: unknown }> {
  const dialog = await screen.findByRole("dialog", { name: title })
  await within(dialog).findByLabelText("Planned changes")
  const call = calls.find((c) => c.path.endsWith("/plan"))
  return { path: call?.path ?? "", body: call?.body }
}

test("an off, supported integration shows what was detected and plans docker.enable", async () => {
  const { calls } = dpRender(dpDocker())
  const detection = await screen.findByLabelText("Docker detection")
  const chips = Array.from(detection.querySelectorAll("[aria-label]")).map((el) => el.getAttribute("aria-label"))
  expect(chips).toEqual(["Docker: 29.9.1", "Firewall backend: iptables", "Docker chains: nft", "UFW chains: nft"])
  expect(detection.textContent).toContain("Raw-table protection loaded")
  expect(detection.textContent).toContain("Supported")
  expect(screen.getByText("off").textContent).toBe("off")
  expect(screen.queryByRole("button", { name: "Disable integration" })).toBeNull()
  await userEvent.setup().click(screen.getByRole("button", { name: "Enable integration" }))
  expect(await dpPlanned(calls, "Enable the Docker integration")).toEqual({ path: "/api/v1/hosts/h1/actions/firewall.docker.enable/v1/plan", body: { input: {} } })
})

test("an unsupported combination lists its reasons and cannot be enabled", async () => {
  dpRender(dpDocker({ supported: false, health: "unsupported", unsupported: ["Docker's chains are in the legacy variant and UFW's in nft", "Docker's raw protection is not loaded"] }))
  expect((await screen.findByText("Unsupported Docker configuration")).textContent).toBe("Unsupported Docker configuration")
  const reasons = within(screen.getByRole("list", { name: "Unsupported Docker reasons" })).getAllByRole("listitem")
  expect(reasons.map((li) => li.textContent)).toEqual(["Docker's chains are in the legacy variant and UFW's in nft", "Docker's raw protection is not loaded"])
  expect(screen.getByRole("button", { name: "Enable integration" }).hasAttribute("disabled")).toBe(true)
})

test("a healthy integration offers Disable and plans docker.disable", async () => {
  const { calls } = dpRender(dpDocker({ enabled: true, health: "ok" }))
  await userEvent.setup().click(await screen.findByRole("button", { name: "Disable integration" }))
  expect(screen.queryByRole("button", { name: "Enable integration" })).toBeNull()
  expect(screen.queryByRole("button", { name: "Repair" })).toBeNull()
  expect(await dpPlanned(calls, "Disable the Docker integration")).toEqual({ path: "/api/v1/hosts/h1/actions/firewall.docker.disable/v1/plan", body: { input: {} } })
})

test("a broken integration lists its issues and plans docker.repair", async () => {
  const { calls } = dpRender(
    dpDocker({
      enabled: true,
      health: "broken",
      issues: [
        { level: "broken", reason: "the block is missing from /etc/ufw/after.rules", repairable: true },
        { level: "degraded", reason: "network public is not protected", repairable: false },
      ],
    }),
  )
  const issues = within(await screen.findByRole("list", { name: "Docker health issues" })).getAllByRole("listitem")
  expect(issues.map((li) => li.textContent)).toEqual(["brokenthe block is missing from /etc/ufw/after.rules", "degradednetwork public is not protected"])
  await userEvent.setup().click(screen.getByRole("button", { name: "Repair" }))
  expect(await dpPlanned(calls, "Repair the Docker integration")).toEqual({ path: "/api/v1/hosts/h1/actions/firewall.docker.repair/v1/plan", body: { input: {} } })
})

test("foreign DOCKER-USER rules are listed and can be discarded only by asking", async () => {
  const { calls } = dpRender(dpDocker({ enabled: true, health: "broken", foreignRules: ["-A DOCKER-USER -s 192.0.2.0/24 -j DROP"] }))
  const rules = within(await screen.findByRole("list", { name: "Foreign DOCKER-USER rules" })).getAllByRole("listitem")
  expect(rules.map((li) => li.textContent)).toEqual(["-A DOCKER-USER -s 192.0.2.0/24 -j DROP"])
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Repair and discard foreign rules" }))
  expect(await dpPlanned(calls, "Repair the Docker integration and discard foreign rules")).toEqual({
    path: "/api/v1/hosts/h1/actions/firewall.docker.repair/v1/plan",
    body: { input: { discardForeign: true } },
  })
})

test("without foreign rules the repair cannot discard anything", async () => {
  dpRender(dpDocker({ enabled: true, health: "degraded", issues: [{ level: "degraded", reason: "network public is not protected", repairable: true }] }))
  await screen.findByRole("button", { name: "Repair" })
  expect(screen.queryByRole("button", { name: "Repair and discard foreign rules" })).toBeNull()
  expect(screen.queryByRole("list", { name: "Foreign DOCKER-USER rules" })).toBeNull()
})

test("manual route rules to containers are listed with what they do not do", async () => {
  dpRender(dpDocker({ manualRoutes: ["allow in on docker0 out on docker0 to 172.17.0.2 port 80 proto tcp"] }))
  const routes = within(await screen.findByRole("list", { name: "Manual route rules" })).getAllByRole("listitem")
  expect(routes.map((li) => li.textContent)).toEqual(["allow in on docker0 out on docker0 to 172.17.0.2 port 80 proto tcp"])
  expect(screen.getByText(/do nothing for Docker until a container rule/).textContent).toContain("container rule")
})

test("the networks table says which networks are protected", async () => {
  dpRender(dpDocker())
  const table = await screen.findByRole("table", { name: "Docker networks" })
  const rows = within(table).getAllByRole("row").slice(1).map((r) => within(r).getAllByRole("cell").map((c) => c.textContent))
  expect(rows).toEqual([
    ["bridge", "docker0", "172.17.0.0/16", "Protected"],
    ["public", "dppublic", "203.0.113.0/24", "Not protected: custom bridge name with a non-private subnet"],
  ])
})

test("the private sources editor receives the status", async () => {
  dpRender(dpDocker())
  expect((await screen.findByTestId("docker-sources")).textContent).toBe("h1: 10.0.0.0/8, 100.64.0.0/10")
})

test("a host without Docker shows why and offers nothing", async () => {
  dpRender(dpDocker({ available: false, reason: "the Docker socket is not present", version: undefined, driver: undefined, dockerVariant: undefined, ufwVariant: undefined, rawProtection: false, supported: false, networks: [] }))
  expect((await screen.findByText("Docker is not available on this host: the Docker socket is not present")).textContent).toContain("socket is not present")
  expect(screen.queryByRole("button")).toBeNull()
  expect(screen.queryByTestId("docker-sources")).toBeNull()
  expect(screen.queryByLabelText("Docker detection")).toBeNull()
})

test("a failed read shows the server's reason", async () => {
  dpRender(dpDocker(), {
    [DOCKER]: { status: 409, body: { type: "about:blank", title: "Unavailable", status: 409, detail: "the firewall module is unavailable on this host", code: "module.unavailable" } },
  })
  expect((await screen.findByRole("alert")).textContent).toContain("Couldn't load the Docker integration: the firewall module is unavailable on this host")
  expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy()
})

const dpLine = (state: DockerState) => backendLine(dockerStates[state], true)?.text.replace(/`/g, "")

test.each((Object.keys(dockerStates) as DockerState[]).filter((state) => state !== "worst").map((state) => [state, dpLine(state)]))("the card of %s says: %s", async (state, text) => {
  dpRender(dockerStates[state as DockerState])
  const card = await screen.findByRole("region", { name: "Docker integration" })
  const lines = within(card).getAllByText((_, el) => el?.tagName === "P").map((p) => p.textContent).filter((said) => /^(Docker (uses|starts|does)|Nothing keeps|Update the agent)/.test(said))
  expect(lines).toEqual(text === undefined ? [] : [text])
})

test("Darkpanel's table has a pill of its own, and Docker's chains are told on iptables only", async () => {
  const pills = async (state: DockerState) => {
    const { unmount } = dpRender(dockerStates[state])
    const text = (await screen.findByLabelText("Docker detection")).textContent
    unmount()
    return [/Darkpanel table: (\w+?)Docker/.exec(text)?.[1], text.includes("Docker chains")]
  }
  expect([await pills("unpinned"), await pills("prepared"), await pills("nftablesClosed"), await pills("nftablesOff")]).toEqual([
    [undefined, true], ["loaded", true], ["missing", false], [undefined, false],
  ])
})

test("Enable keeps Docker on iptables unless the box is cleared", async () => {
  const { calls } = dpRender(dockerStates.off)
  const user = userEvent.setup()
  const box = await screen.findByRole("checkbox", { name: "Keep Docker on iptables" })
  expect(box.getAttribute("aria-checked")).toBe("true")
  await user.click(screen.getByRole("button", { name: "Enable integration" }))
  expect(await dpPlanned(calls, "Enable the Docker integration")).toMatchObject({ body: { input: { pinBackend: true } } })
  await user.keyboard("{Escape}")
  calls.length = 0
  await user.click(box)
  await user.click(screen.getByRole("button", { name: "Enable integration" }))
  expect(await dpPlanned(calls, "Enable the Docker integration")).toMatchObject({ body: { input: {} } })
})

test.each<[state: DockerState, button: string, title: string, input: Record<string, unknown>]>([
  ["unpinned", "Keep iptables", "Keep Docker on iptables", { pinBackend: true }],
  ["nextNftables", "Prepare now", "Load Darkpanel's table for Docker", { gateOnly: true }],
  ["nextNotAtBoot", "Prepare now", "Load Darkpanel's table for Docker", { gateOnly: true }],
])("%s: %s plans a repair of its own", async (state, button, title, input) => {
  const { calls } = dpRender(dockerStates[state])
  await userEvent.setup().click(await screen.findByRole("button", { name: button }))
  expect(await dpPlanned(calls, title)).toEqual({ path: "/api/v1/hosts/h1/actions/firewall.docker.repair/v1/plan", body: { input } })
})

test("a viewer reads all and changes nothing", async () => {
  for (const state of ["unpinned", "off", "nextNftables", "nftablesClosed", "denied"] as const) {
    const { unmount } = dpRender(dockerStates[state], {}, { hostScope: "read" })
    const card = within(await screen.findByRole("region", { name: "Docker integration" }))
    const names = card.getAllByRole("button").map((button) => button.getAttribute("aria-label") ?? button.textContent)
    expect(names.filter((name) => !/^(Copy|About|What a switch)/.test(name)), state).toEqual(["How to change the backend"])
    unmount()
  }
})

test("Repair is offered only for an issue that it settles; an older agent does not say which", async () => {
  const issue = { level: "broken", reason: "Docker's nftables rules are incomplete." } as const
  const { unmount } = dpRender(dockerStates.denied)
  await screen.findByRole("button", { name: "Disable integration" })
  expect(screen.queryByRole("button", { name: "Repair" })).toBeNull()
  unmount()
  dpRender({ ...dockerStates.oldAgent, health: "broken", issues: [issue] })
  expect(await screen.findByRole("button", { name: "Repair" })).toBeTruthy()
})

test("what keeps Darkpanel from a repair is named, and no Repair is offered", async () => {
  dpRender(dockerStates.nftablesBlocked)
  const reasons = within(await screen.findByRole("list", { name: "Reasons against a repair" })).getAllByRole("listitem")
  expect(reasons.map((li) => li.textContent)).toEqual(["nftables table inet mine has a base chain with rules"])
  expect(screen.queryByRole("button", { name: "Repair" })).toBeNull()
})

test("a host that must not go to nftables has no green pill, but the reasons and the way back", async () => {
  dpRender(dockerStates.nextAgainst)
  const reasons = within(await screen.findByRole("list", { name: "Reasons against nftables" })).getAllByRole("listitem")
  expect(reasons.map((li) => li.textContent)).toEqual(dockerStates.nextAgainst.backend!.against)
  expect(screen.queryByText("Prepared for nftables")).toBeNull()
  expect(screen.getByText(/^To stay on iptables/).textContent).toContain("/etc/docker/daemon.json")
})

test("an issue has its detail in a tip and its command with Copy", async () => {
  dpRender(dockerStates.nftablesClosed)
  const [table, docker] = within(await screen.findByRole("list", { name: "Docker health issues" })).getAllByRole("listitem")
  await userEvent.setup().hover(within(table!).getByRole("button", { name: "About: Darkpanel's table for Docker is not loaded." }))
  expect((await screen.findByRole("tooltip")).textContent).toContain("Published ports are closed, and containers have no connections.")
  expect(within(table!).queryByRole("button", { name: /^Copy/ })).toBeNull()
  expect(within(docker!).getByRole("group", { name: "Run on the host" }).textContent).toContain("sudo systemctl restart docker")
})

test("issues in a row that one command settles show it once, after the last", async () => {
  dpRender(dockerStates.nextNftables)
  const issues = within(await screen.findByRole("list", { name: "Docker health issues" })).getAllByRole("listitem")
  const commands = issues.map((li) => within(li).queryByRole("group", { name: "Run on the host" }) !== null)
  expect(commands).toEqual([false, false, false, false, false, true, true])
})

test("on nftables foreign rules cannot be discarded, and manual denials stand apart from routes without effect", async () => {
  dpRender(dockerStates.denied)
  const rules = async (name: string) => within(await screen.findByRole("list", { name })).getAllByRole("listitem").map((li) => li.textContent)
  expect(await rules("Manual rules that close container ports")).toEqual(["deny route proto tcp from any to 172.17.0.3 port 443"])
  expect(await rules("Manual route rules")).toEqual(["allow route proto tcp from any to 172.17.0.2 port 80"])
  expect(screen.getByText("These rules in DOCKER-USER stop working at the next start of the host.")).toBeTruthy()
  expect(screen.queryByRole("button", { name: "Repair and discard foreign rules" })).toBeNull()
})

test("without Darkpanel's table the rules that open container ports stand in a list of their own", async () => {
  dpRender(dockerStates.nftablesSome)
  const rules = within(await screen.findByRole("list", { name: "Manual rules that open container ports" })).getAllByRole("listitem")
  expect(rules.map((li) => li.textContent)).toEqual(["allow route in on eth0 out on docker0 (manual)"])
  expect(screen.getByText("These manual rules open container ports while Darkpanel's table is not loaded:")).toBeTruthy()
  expect(screen.queryByRole("list", { name: "Manual route rules" })).toBeNull()
})

test("ports that are open past Darkpanel's rules, and those that nobody could judge, are named", async () => {
  dpRender(dockerStates.nftablesUnknown)
  const ports = async (name: string) => within(await screen.findByRole("list", { name })).getAllByRole("listitem").map((li) => li.textContent)
  expect(await ports("Open published ports")).toEqual(["port 9090/tcp of app over IPv6"])
  expect(await ports("Published ports that may be open")).toEqual(["port 8443/tcp of web", "port 203.0.113.1:8082/tcp of web"])
  expect(screen.getByText(/^Not protected/).textContent).toContain("whether port 8443/tcp of web is closed cannot be told")
})

test("an older agent offers its update to an admin and no guide", async () => {
  const hosts = { "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [makeHost({ id: "h1" })] } } } }
  const { unmount } = dpRender(dockerStates.oldAgent, hosts)
  expect(await screen.findByRole("button", { name: "Update agent" })).toBeTruthy()
  expect(screen.queryByRole("button", { name: "How to change the backend" })).toBeNull()
  expect(screen.getByRole("button", { name: "Disable integration" })).toBeTruthy()
  unmount()
  dpRender(dockerStates.oldAgent, hosts, { hostScope: "operate" })
  await screen.findByText("Update the agent to see which firewall backend Docker uses.")
  expect(screen.queryByRole("button", { name: "Update agent" })).toBeNull()
})

test("a host that goes offline keeps its last card under the error", async () => {
  let online = true
  const { client } = dpRender(dockerStates.nftables, {
    [DOCKER]: () => (online ? { body: dockerStates.nftables } : { status: 503, body: { type: "about:blank", title: "Offline", status: 503, detail: "the host is offline", code: "host.offline" } }),
  })
  await screen.findByRole("region", { name: "Docker integration" })
  online = false
  await client.invalidateQueries()
  const alert = await screen.findByRole("alert")
  expect(alert.textContent).toContain("Couldn't load the Docker integration: ")
  const card = screen.getByRole("region", { name: "Docker integration" })
  expect(alert.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  online = true
  await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }))
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull())
})

test("the Docker panel has no accessibility violations", async () => {
  const { container } = dpRender(dpDocker({ enabled: true, health: "broken", issues: [{ level: "broken", reason: "the block is missing" }], foreignRules: ["-A DOCKER-USER -j DROP"], manualRoutes: ["allow in on docker0 to 172.17.0.2"] }))
  await screen.findByRole("table", { name: "Docker networks" })
  expect(await axe(container)).toHaveNoViolations()
})

test("container rules without a row in the rules table are listed and can be deleted", async () => {
  const binding = { selector: "web", hostPort: 8080, proto: "tcp" } as const
  const allow: ContainerRule = { id: "01JD000000000000000000R001", binding, kind: "allow" }
  const deny: ContainerRule = { id: "01JD000000000000000000R002", binding: { ...binding, hostAddr: "2001:db8::10" }, kind: "deny", from: "2001:db8:1::7/128" }
  const row: Rule = { id: "u1", origin: "darkpanel", action: "allow", direction: "route", proto: "tcp", from: "any", to: "172.17.0.2", toPort: "80", family: "v4", comment: `ctr ${allow.id}` }
  for (const available of [true, false]) {
    const { calls, unmount } = dpRender(dpDocker({ enabled: true, health: "ok", available, rules: [allow, deny] }), {}, { ufwRules: [row] })
    const list = within(await screen.findByRole("list", { name: "Container rules without a row" }))
    expect(list.getAllByRole("listitem").map((li) => li.textContent)).toEqual(["deny 2001:db8:1::7/128 to web on [2001:db8::10]:8080/tcpDelete"])
    await userEvent.setup().click(list.getByRole("button", { name: "Delete container rule: deny 2001:db8:1::7/128 to web on [2001:db8::10]:8080/tcp" }))
    expect(await dpPlanned(calls, "Remove container rule: deny 2001:db8:1::7/128 to web on [2001:db8::10]:8080/tcp")).toEqual({
      path: "/api/v1/hosts/h1/actions/firewall.container.remove/v1/plan",
      body: { input: { id: deny.id } },
    })
    unmount()
  }
  dpRender(dpDocker({ rules: [deny] }), {}, { ufwRules: [{ ...row, origin: "manual", comment: `ctr ${deny.id}` }], hostScope: "read" })
  expect(await screen.findByRole("list", { name: "Container rules without a row" })).toBeTruthy()
  expect(screen.queryByRole("button", { name: /^Delete container rule/ })).toBeNull()
})
