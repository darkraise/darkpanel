import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { describe, expect, test } from "vitest"
import { expectNoAxeViolations, focusedName } from "@/test/a11y"
import { makeChange, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { devicesAdded, hostDetails, hostIdOf, hostLists, networkLists, networks, refusals } from "./fixtures"
import WireguardGlobal from "./global"
import WireguardRoutes from "./routes"
import type { DeviceAdded, HostDetails, NetworkDetails } from "./types"
import { wireguardKey } from "./wireguard"

const actionOf = (name: string, op = "read") => `POST /api/v1/actions/wireguard.${name}/v1/${op}`
const LIST = actionOf("network.list")
const GET = actionOf("network.get")
const HOSTS = actionOf("host.list")
const HELD = actionOf("host.get")

const ok = (output: unknown): StubResponse => ({ body: { output } })
const hang: StubHandler = () => new Promise(() => {})
const broken: StubHandler = { status: 500, body: { code: "internal", detail: "boom", status: 500 } }
const absent: StubHandler = { status: 404, body: { code: "not_found", detail: "there is no network office", status: 404 } }

const WORST_MS = 60_000

function show(path: string, routes: Record<string, StubHandler>) {
  stubFetch(routes)
  return renderWithProviders(
    <Routes>
      <Route path="/wireguard/*" element={<WireguardGlobal />} />
      <Route path="/hosts/h1/wireguard/*" element={<WireguardRoutes hostId="h1" />} />
    </Routes>,
    { path },
  )
}

const text = (t: string | RegExp) => () => screen.findByText(t)
const loading = (name: string) => () => screen.findByRole("status", { name })
const rows = (table: string, n: number) => async () => expect((await screen.findByRole<HTMLTableElement>("table", { name: table })).rows).toHaveLength(n + 1)

describe("the list of networks", () => {
  test.each<[string, StubHandler, () => Promise<unknown>]>([
    ["loading", hang, loading("Loading the networks")],
    ["error", broken, text("Couldn't load the networks: boom")],
    ["empty", ok(networkLists.empty), text("No networks yet")],
    ["every state", ok(networkLists.default), rows("Networks", 6)],
    ["worst case", ok(networkLists.worst), rows("Networks", 20)],
  ])("%s", async (_, list, shown) => {
    const { container } = show("/wireguard", { [LIST]: list })
    await shown()
    await expectNoAxeViolations(container)
  })
})

describe("the page of a network", () => {
  test.each<[string, StubHandler, () => Promise<unknown>]>([
    ["loading", hang, loading("Loading the network")],
    ["error", broken, text("Couldn't load the network: boom")],
    ["unknown name", absent, text("There is no network office.")],
    ["one host and no device", ok(networks.oneHost), text("Add another host or a device.")],
    ["no devices", ok(networks.noDevices), text("Add a phone or laptop.")],
  ])("%s", async (_, get, shown) => {
    const { container } = show("/wireguard/office", { [GET]: get })
    await shown()
    await expectNoAxeViolations(container)
  })

  test.each(Object.entries<NetworkDetails>(networks))(
    "%s",
    async (_, details) => {
      const { container } = show("/wireguard/office", { [GET]: ok(details) })
      await rows("Hosts", details.members.length)()
      if (details.devices.length > 0) await rows("Devices", Math.min(details.devices.length, 50))()
      await expectNoAxeViolations(container)
    },
    WORST_MS,
  )
})

describe("the dialog that creates a network", () => {
  async function open(hosts: StubHandler, routes: Record<string, StubHandler> = {}) {
    show("/wireguard", { [LIST]: ok(networkLists.empty), [HOSTS]: hosts, ...routes })
    // The button stands elsewhere once the list is there.
    await screen.findByText("No networks yet")
    const user = userEvent.setup()
    await user.click(screen.getByRole("button", { name: "Create network" }))
    return user
  }

  test.each<[string, StubHandler, () => Promise<unknown>]>([
    ["loading", hang, text("Asking the hosts, up to 10 s")],
    ["error", broken, text("Couldn't load the hosts: boom")],
    ["empty", ok(hostLists.none), text("No host can be added")],
    ["worst case", ok(hostLists.worst), async () => expect(await screen.findAllByRole("checkbox")).toHaveLength(67)],
  ])(
    "%s",
    async (_, hosts, shown) => {
      await open(hosts)
      await shown()
      await expectNoAxeViolations(screen.getByRole("dialog"))
    },
    WORST_MS,
  )

  test("two hosts refused, each at its check box", async () => {
    const chosen = ["home-1", "web-1", "web-2"]
    const errors = [0, 2].map((i) => ({ path: `/hosts/${i}`, message: refusals[hostIdOf(chosen[i]!)] }))
    const user = await open(ok(hostLists.default), { [actionOf("network.create", "plan")]: { status: 400, body: { code: "request.invalid_input", detail: "2 hosts cannot join", status: 400, errors } } })
    for (const name of chosen) await user.click(await screen.findByRole("checkbox", { name }))
    await user.type(screen.getByLabelText("Name"), "office")
    await user.click(screen.getByRole("button", { name: "Review change" }))
    await screen.findByText(refusals[hostIdOf("web-2")]!)
    const said = chosen.map((name) => {
      const box = screen.getByRole("checkbox", { name })
      return [box.getAttribute("aria-invalid"), document.getElementById(box.getAttribute("aria-describedby") ?? "")?.textContent]
    })
    expect(said).toEqual([["true", refusals[hostIdOf("home-1")]], ["false", undefined], ["true", refusals[hostIdOf("web-2")]]])
    await waitFor(() => expect(focusedName()).toBe("home-1"))
    await expectNoAxeViolations(screen.getByRole("dialog"))
  })
})

// press clicks what has this name, and menu an item of a row's menu.
async function press(name: string | RegExp, role = "button") {
  await userEvent.setup().click(await screen.findByRole(role, { name }))
}
async function menu(of: string, item: string) {
  await press(`Actions for ${of}`)
  await press(item, "menuitem")
}

const dialog = (name: string) => screen.findByRole("dialog", { name })
const type = async (label: string, text: string) => userEvent.setup().type(await screen.findByLabelText(label), text)

describe("the sheet of a host", () => {
  test.each<[string, NetworkDetails, string, number]>([
    ["reached through the network", networks.connected, "home-1", 4],
    ["down for each reason, and impossible", networks.down, "home-1", 8],
    ["what needs a step", networks.firewallRefused, "web-2", 2],
    ["worst case", networks.allDown, networks.allDown.members[0]!.host, 20],
  ])(
    "%s",
    async (_, details, host, connections) => {
      show("/wireguard/office", { [GET]: ok(details) })
      await press(host)
      await dialog(`${host} in office`)
      await rows("Connections in office", connections)()
      await expectNoAxeViolations(screen.getByRole("dialog"))
    },
    WORST_MS,
  )

  test("no other host", async () => {
    show("/wireguard/office", { [GET]: ok(networks.oneHost) })
    await press("web-1")
    const sheet = await dialog("web-1 in office")
    expect(within(sheet).getByText("No other host yet")).toBeTruthy()
    await expectNoAxeViolations(sheet)
  })
})

describe("the dialogs for hosts", () => {
  const office = (over: Record<string, StubHandler> = {}) => show("/wireguard/office", { [GET]: ok(networks.connected), [HOSTS]: ok(hostLists.joining), ...over })
  const refuse = (path: string, message: string): StubHandler => ({ status: 400, body: { code: "request.invalid_input", detail: message, status: 400, errors: [{ path, message }] } })

  test.each<[string, StubHandler, () => Promise<unknown>]>([
    ["loading", hang, text("Asking the hosts, up to 10 s")],
    ["error", broken, text("Couldn't load the hosts: boom")],
    ["empty", ok(hostLists.none), text("ct-1: WireGuard is not loaded on the machine this container runs on")],
    ["worst case", ok(hostLists.worst), async () => screen.findByRole("combobox", { name: "Host" })],
  ])("add a host: %s", async (_, hosts, shown) => {
    office({ [HOSTS]: hosts })
    await press("Add host")
    await shown()
    await expectNoAxeViolations(await dialog("Add a host"))
  }, WORST_MS)

  test("add a host: a refused address stands at its field and takes the focus", async () => {
    const said = "home-1 has this address and port."
    office({ [actionOf("host.add", "plan")]: refuse("/endpoint", said) })
    await press("Add host")
    const picker = await screen.findByRole("combobox", { name: "Other hosts reach it at" })
    await press("Review change")
    await screen.findByText(said)
    expect(document.getElementById(picker.getAttribute("aria-describedby")!)!.textContent).toBe(said)
    await waitFor(() => expect(focusedName()).toBe("Other hosts reach it at"))
    await expectNoAxeViolations(screen.getByRole("dialog"))
  })

  test("the address of a host", async () => {
    office()
    await menu("web-2", "Change address")
    const at = await screen.findByRole("combobox", { name: "Other hosts reach it at" })
    expect(at.textContent).toBe("203.0.113.25, its own address")
    await expectNoAxeViolations(await dialog("Address of web-2"))
  })

  test("the settings, with an MTU that is refused at its field", async () => {
    office()
    await menu("office", "Settings")
    await userEvent.setup().clear(await screen.findByLabelText("MTU"))
    await press("Review change")
    await screen.findByText("Enter an MTU from 1280 to 1420.")
    await waitFor(() => expect(focusedName()).toBe("MTU"))
    await expectNoAxeViolations(await dialog("Settings of office"))
  })
})

describe("the dialogs for devices", () => {
  const added = (output: DeviceAdded | null): Record<string, StubHandler> => ({
    [actionOf("device.add", "plan")]: { body: makePlan("wireguard.device.add") },
    [actionOf("device.add", "apply")]: { body: makeChange("wireguard.device.add", output) },
  })

  test.each<[string, NetworkDetails, () => Promise<unknown>]>([
    ["each reason why a host cannot be chosen", networks.mixed, text("Only in the same network")],
    ["no host with an address", networks.noAddress, text("No host has an address a device can reach.")],
  ])("add a device: %s", async (_, details, shown) => {
    show("/wireguard/office", { [GET]: ok(details) })
    await press("Add device")
    await shown()
    await press(/^The device made its own key/, "checkbox")
    await screen.findByLabelText("Public key of the device")
    await expectNoAxeViolations(await dialog("Add a device"))
  })

  test("add a device: worst case, with as many hosts as it can have", async () => {
    show("/wireguard/datacenter-x", { [GET]: ok(networks.worst) })
    await press("Add device")
    const boxes = await screen.findAllByRole("checkbox", { name: /^web-/ })
    for (const box of boxes.slice(0, 8)) await userEvent.setup().click(box)
    expect(boxes.map((b) => b.hasAttribute("disabled")).filter(Boolean)).toHaveLength(56)
    await expectNoAxeViolations(await dialog("Add a device"))
  }, WORST_MS)

  test.each<[string, DeviceAdded | null, () => Promise<unknown>]>([
    ["one host", devicesAdded.oneHost, () => screen.findByRole("img", { name: "QR code of the configuration of phone" })],
    ["eight hosts", devicesAdded.eightHosts, () => screen.findByRole("button", { name: "Download office.conf" })],
    ["none in the answer", null, text(/^The device was added, but its configuration did not arrive/)],
    ["the question before it closes", devicesAdded.oneHost, async () => {
      await userEvent.setup().keyboard("{Escape}")
      await screen.findByRole("alertdialog", { name: "Close without saving?" })
    }],
  ])("the configuration: %s", async (_, output, shown) => {
    show("/wireguard/office", { [GET]: ok(networks.oneHost), ...added(output) })
    await press("Add device")
    await type("Name", "phone")
    await press("Review change")
    await press("Apply")
    const config = await dialog("Configuration of phone")
    await shown()
    await expectNoAxeViolations(screen.queryByRole("alertdialog") ?? config)
  })

  test("what to change: each value of eight hosts with a new key", async () => {
    show("/wireguard/datacenter-x", { [GET]: ok(networks.worst) })
    const [first] = networks.worst.devices
    await menu(first!.name, "What to change")
    const values = await dialog(`What to change on ${first!.name}`)
    expect(within(values).getAllByRole("textbox")).toHaveLength(16)
    await expectNoAxeViolations(values)
  }, WORST_MS)
})

describe("the tab of a host", () => {
  test.each<[string, StubHandler, () => Promise<unknown>]>([
    ["loading", hang, loading("Loading WireGuard")],
    ["error", broken, text("Couldn't load WireGuard: boom")],
    ["empty", ok(hostDetails.empty), text("Not in a network")],
    ["offline", ok(hostDetails.offline), text("web-2 is offline. What else it holds cannot be read.")],
    ["no part of a network here", ok(hostDetails.unknown), rows("Not part of a network here", 1)],
    ["other interfaces", ok(hostDetails.interfaces), text("wg0, port 51820, 1 peer")],
    ["a rule that its firewall refused", ok(hostDetails.refused), text(/^The firewall of web-3 refused a rule\. Next try at /)],
  ])("%s", async (_, held, shown) => {
    const { container } = show("/hosts/h1/wireguard", { [HELD]: held })
    await shown()
    await expectNoAxeViolations(container)
  })

  test.each(Object.entries<HostDetails>({ default: hostDetails.default, "worst case": hostDetails.worst }))("%s", async (_, held) => {
    const { container } = show("/hosts/h1/wireguard", { [HELD]: ok(held) })
    for (const { name } of held.networks) await screen.findByRole("table", { name: `Connections in ${name}` })
    await rows("Still to be removed", held.removals.length)()
    await expectNoAxeViolations(container)
  }, WORST_MS)
})

test.each([
  ["networks", "/wireguard", LIST, networkLists.default, () => screen.queryByRole("link", { name: "lab" })],
  ["network", "/wireguard/office", GET, networks.connected, () => screen.queryByText("10.83.7.1")],
])("a failed refresh of the %s keeps the old rows", async (what, path, read, output, row) => {
  let answer: StubHandler = ok(output)
  const { client } = show(path, { [read]: () => answer as StubResponse })
  await waitFor(() => expect(row()).not.toBeNull())
  answer = broken
  await act(() => client.invalidateQueries({ queryKey: wireguardKey() }))
  expect(await screen.findByText(`Couldn't load the ${what}: boom`)).toBeTruthy()
  expect(row()).not.toBeNull()
})

test("a failed refresh of the tab of a host keeps the old rows", async () => {
  let answer: StubHandler = ok(hostDetails.default)
  show("/hosts/h1/wireguard", { [HELD]: () => answer as StubResponse })
  const table = () => screen.queryByRole("table", { name: "Connections in office" })
  await waitFor(() => expect(table()).not.toBeNull())
  answer = broken
  await press("Check now")
  expect(await screen.findByText("Couldn't load WireGuard: boom")).toBeTruthy()
  expect(table()).not.toBeNull()
})

test("a removal that waits for its host has nothing to try again", async () => {
  show("/wireguard", { [LIST]: ok(networkLists.default) })
  await rows("Still to be removed", networkLists.default.removals.length)()
  const waiting = networkLists.default.removals.filter((r) => r.retryAt !== null)
  expect(screen.getAllByRole("button", { name: /^Actions for (lab|test) on / }).map((b) => b.getAttribute("aria-label"))).toEqual(waiting.map((r) => `Actions for ${r.name} on ${r.host}`))
})
