import { act, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import { connectEvents } from "@/api/events"
import { EvtSource } from "@/test/evt-source"
import { makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { hostIdOf, hostLists, networkLists } from "./fixtures"
import { NetworksPage } from "./networks-page"
import type { HostList } from "./types"

test("an event reads the networks again and does not ask the hosts again; Check now does", async () => {
  const calls = stubFetch({
    "POST /api/v1/actions/wireguard.network.list/v1/read": { body: { output: networkLists.default } },
    "POST /api/v1/actions/wireguard.host.list/v1/read": { body: { output: hostLists.default } },
  })
  const count = (action: string) => calls.filter((c) => c.path.includes(action)).length
  const { client } = renderWithProviders(<NetworksPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Create network" }))
  await screen.findByRole("checkbox", { name: "web-1" })
  expect([count("network.list"), count("host.list")]).toEqual([1, 1])

  const close = connectEvents(client)
  const [stream] = EvtSource.instances
  act(() => stream!.emit("change", { changeId: "c1", action: "wireguard.host.sync", state: "completed" }))
  await waitFor(() => expect(count("network.list")).toBe(2))
  act(() => stream!.emit("reset", {}))
  await waitFor(() => expect(count("network.list")).toBe(3))
  expect(count("host.list")).toBe(1)
  close()

  await user.click(screen.getByRole("button", { name: "Check now" }))
  await waitFor(() => expect(count("host.list")).toBe(2))
})

test("a host that was ticked and does not answer any more holds the network up until it is left out", async () => {
  let hosts: HostList = hostLists.default
  const calls = stubFetch({
    "POST /api/v1/actions/wireguard.network.list/v1/read": { body: { output: networkLists.default } },
    "POST /api/v1/actions/wireguard.host.list/v1/read": () => ({ body: { output: hosts } }),
    "POST /api/v1/actions/wireguard.network.create/v1/plan": { body: makePlan("wireguard.network.create") },
  })
  const planned = () => calls.filter((c) => c.path.endsWith("/plan")).map((c) => (c.body as { input: { hosts: unknown } }).input.hosts)
  renderWithProviders(<NetworksPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Create network" }))
  for (const name of ["web-1", "web-2"]) await user.click(await screen.findByRole("checkbox", { name }))
  await user.type(screen.getByLabelText("Name"), "office")

  hosts = { hosts: hosts.hosts.map((h) => (h.name === "web-2" ? { ...h, state: "silent", reason: "No answer", endpoints: [] } : h)) }
  await user.click(screen.getByRole("button", { name: "Check now" }))
  const box = screen.getByRole("checkbox", { name: "web-2" })
  await waitFor(() => expect(box.getAttribute("aria-invalid")).toBe("true"))
  expect(document.getElementById(box.getAttribute("aria-describedby")!)!.textContent).toBe("No answer")
  await user.click(screen.getByRole("button", { name: "Review change" }))
  expect(planned()).toEqual([])
  await user.click(box)
  await user.click(screen.getByRole("button", { name: "Review change" }))
  await waitFor(() => expect(planned()).toEqual([[{ hostId: hostIdOf("web-1"), endpoint: "203.0.113.7" }]]))
})
