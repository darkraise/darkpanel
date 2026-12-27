import { act, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import { connectEvents } from "@/api/events"
import { EvtSource } from "@/test/evt-source"
import { makeChange, makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { hostDetails } from "./fixtures"
import { HostTab } from "./host-tab"

test("an event does not ask the host again; Check now and a change that is made here do", async () => {
  const calls = stubFetch({
    "POST /api/v1/actions/wireguard.host.get/v1/read": { body: { output: hostDetails.default } },
    "POST /api/v1/actions/wireguard.host.clear/v1/plan": { body: makePlan("wireguard.host.clear") },
    "POST /api/v1/actions/wireguard.host.clear/v1/apply": { body: makeChange("wireguard.host.clear", null) },
    "GET /api/v1/changes/c1": { body: makeChange("wireguard.host.clear", null) },
  })
  const asked = () => calls.filter((c) => c.path.includes("wireguard.host.get")).length
  const { client } = renderWithProviders(<HostTab hostId="h1" />)
  const user = userEvent.setup()
  await screen.findByRole("table", { name: "Connections in office" })

  const close = connectEvents(client)
  const [stream] = EvtSource.instances
  act(() => stream!.emit("change", { changeId: "c2", action: "wireguard.interface.apply", state: "completed" }))
  act(() => stream!.emit("reset", {}))
  close()
  await user.click(screen.getByRole("button", { name: "Check now" }))
  await waitFor(() => expect(asked()).toBe(2))

  await user.click(screen.getByRole("button", { name: "Remove old-site" }))
  await user.click(await screen.findByRole("button", { name: "Remove" }))
  await waitFor(() => expect(asked()).toBe(3))
  expect(calls.find((c) => c.path.endsWith("wireguard.host.clear/v1/plan"))!.body).toEqual({ input: { network: hostDetails.default.others[0]!.network, hostId: "h1" } })
})
