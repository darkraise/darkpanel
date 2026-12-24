import { act, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { expect, test } from "vitest"
import { makePlan, renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { hostIdOf, hostLists, networks } from "./fixtures"
import { NetworkPage } from "./network-page"
import type { HostList, HostOption, NetworkDetails } from "./types"
import { wireguardKey } from "./wireguard"

const GET = "POST /api/v1/actions/wireguard.network.get/v1/read"
const HOSTS = "POST /api/v1/actions/wireguard.host.list/v1/read"

function show(routes: Record<string, StubHandler>) {
  const calls = stubFetch(routes)
  const { client } = renderWithProviders(
    <Routes>
      <Route path="/wireguard/:network" element={<NetworkPage />} />
    </Routes>,
    { path: "/wireguard/office" },
  )
  const inputs = () => calls.filter((c) => c.path.endsWith("/plan")).map((c) => (c.body as { input: unknown }).input)
  return { client, inputs, user: userEvent.setup() }
}

type User = ReturnType<typeof userEvent.setup>

async function pick(user: User, field: string, option: string) {
  await user.click(await screen.findByRole("combobox", { name: field }))
  await user.click(await screen.findByRole("option", { name: option }))
  // A list that closes takes the focus back, and with it what is typed meanwhile.
  await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull())
}

async function choose(user: User, of: string, item: string) {
  await user.click(await screen.findByRole("button", { name: `Actions for ${of}` }))
  await user.click(await screen.findByRole("menuitem", { name: item }))
}

const without = ({ hosts }: HostList, host: string, over: Partial<HostOption>): HostList => ({ hosts: hosts.map((h) => (h.name === host ? { ...h, ...over } : h)) })

test("a chosen host stays chosen with its address when it does not answer any more, and is not planned", async () => {
  let hosts: HostList = hostLists.joining
  const { inputs, user } = show({
    [GET]: { body: { output: networks.connected } },
    [HOSTS]: () => ({ body: { output: hosts } }),
    "POST /api/v1/actions/wireguard.host.add/v1/plan": { body: makePlan("wireguard.host.add") },
  })
  await user.click(await screen.findByRole("button", { name: "Add host" }))
  await pick(user, "Host", "web-4")
  await pick(user, "Other hosts reach it at", "Another address")
  await user.type(screen.getByLabelText("Address"), "198.51.100.40")

  hosts = without(hostLists.joining, "web-4", { state: "silent", reason: "No answer", endpoints: [] })
  await user.click(screen.getByRole("button", { name: "Check now" }))
  await waitFor(() => expect(screen.getByRole("combobox", { name: "Host" }).getAttribute("aria-invalid")).toBe("true"))
  const host = screen.getByRole("combobox", { name: "Host" })
  expect(host.textContent).toContain("web-4")
  expect(document.getElementById(host.getAttribute("aria-describedby")!)!.textContent).toBe("No answer")
  await user.click(screen.getByRole("button", { name: "Review change" }))
  expect(inputs()).toEqual([])

  hosts = hostLists.joining
  await user.click(screen.getByRole("button", { name: "Check now" }))
  expect((await screen.findByLabelText<HTMLInputElement>("Address")).value).toBe("198.51.100.40")
  await user.click(screen.getByRole("button", { name: "Review change" }))
  await waitFor(() => expect(inputs()).toEqual([{ network: "office", hostId: hostIdOf("web-4"), endpoint: "198.51.100.40" }]))
})

test("the settings send only what was changed there", async () => {
  let details: NetworkDetails = networks.connected
  const { client, inputs, user } = show({
    [GET]: () => ({ body: { output: details } }),
    "POST /api/v1/actions/wireguard.network.update/v1/plan": { body: makePlan("wireguard.network.update") },
  })
  await choose(user, "office", "Settings")
  await screen.findByLabelText("MTU")
  // Meanwhile another admin adds a host that needs a smaller MTU, and closes the hosts.
  details = { ...details, network: { ...details.network, mtu: 1370, hostsOpen: false } }
  await act(() => client.invalidateQueries({ queryKey: wireguardKey() }))
  await user.click(screen.getByRole("checkbox", { name: "Devices may reach every port of their hosts" }))
  await user.click(screen.getByRole("button", { name: "Review change" }))
  await waitFor(() => expect(inputs()).toEqual([{ network: "office", devicesOpen: true }]))
})

test("Change address in Add a device leads back to the form with what was typed", async () => {
  const { user } = show({
    [GET]: { body: { output: networks.connected } },
    [HOSTS]: { body: { output: hostLists.joining } },
  })
  await user.click(await screen.findByRole("button", { name: "Add device" }))
  await user.type(await screen.findByLabelText("Name"), "watch")
  await user.click(screen.getByRole("button", { name: "Change address of home-2" }))
  await screen.findByRole("dialog", { name: "Address of home-2" })
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Add a device" })).toBeNull())
  await user.click(screen.getByRole("button", { name: "Cancel" }))
  await screen.findByRole("dialog", { name: "Add a device" })
  expect(screen.getByLabelText<HTMLInputElement>("Name").value).toBe("watch")
})

test("Try again is offered only where it changes something", async () => {
  const items = async (user: User, host: string) => {
    await user.click(await screen.findByRole("button", { name: `Actions for ${host}` }))
    const labels = (await screen.findAllByRole("menuitem")).map((i) => i.textContent)
    await user.keyboard("{Escape}")
    return labels
  }
  let details: NetworkDetails = networks.waiting
  const { client, user } = show({ [GET]: () => ({ body: { output: details } }) })
  for (const host of ["web-1", "web-2", "home-2"]) expect(await items(user, host)).toEqual(["Change address", "Remove"])
  for (const [next, host] of [[networks.refused, "web-2"], [networks.anotherKey, "web-2"], [networks.ruleDeleted, "web-3"]] as const) {
    details = next
    await act(() => client.invalidateQueries({ queryKey: wireguardKey() }))
    await waitFor(async () => expect(await items(user, host)).toEqual(["Change address", "Try again", "Remove"]))
  }
})
