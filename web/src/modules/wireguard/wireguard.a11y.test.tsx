import { act, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { describe, expect, test } from "vitest"
import { expectNoAxeViolations, focusedName } from "@/test/a11y"
import { renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { hostIdOf, hostLists, networkLists, networks, refusals } from "./fixtures"
import WireguardGlobal from "./global"
import type { NetworkDetails } from "./types"
import { wireguardKey } from "./wireguard"

const actionOf = (name: string, op = "read") => `POST /api/v1/actions/wireguard.${name}/v1/${op}`
const LIST = actionOf("network.list")
const GET = actionOf("network.get")
const HOSTS = actionOf("host.list")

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
    </Routes>,
    { path },
  )
}

const text = (t: string) => () => screen.findByText(t)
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
