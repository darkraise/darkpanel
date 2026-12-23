import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { expect, test } from "vitest"
import { makeChange, makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { devicesAdded, hostIdOf, networks } from "./fixtures"
import { NetworkPage } from "./network-page"

test("the private key of a new device is on the page only, and gone with its dialog", async () => {
  const config = devicesAdded.oneHost.config
  const key = /PrivateKey = (.*)/.exec(config)![1]!
  const calls = stubFetch({
    "POST /api/v1/actions/wireguard.network.get/v1/read": { body: { output: networks.oneHost } },
    "POST /api/v1/actions/wireguard.device.add/v1/plan": { body: makePlan("wireguard.device.add") },
    "POST /api/v1/actions/wireguard.device.add/v1/apply": { body: makeChange("wireguard.device.add", devicesAdded.oneHost) },
  })
  const { client } = renderWithProviders(
    <Routes>
      <Route path="/wireguard/:network" element={<NetworkPage />} />
    </Routes>,
    { path: "/wireguard/office" },
  )
  const cached = () => JSON.stringify([client.getQueryCache().getAll().map((q) => [q.queryKey, q.state]), client.getMutationCache().getAll().map((m) => m.state)])
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Add device" }))
  await user.type(screen.getByLabelText("Name"), "phone")
  await user.click(screen.getByRole("button", { name: "Review change" }))
  await user.click(await screen.findByRole("button", { name: "Apply" }))
  await screen.findByRole("dialog", { name: "Configuration of phone" })
  // The only host is chosen from the start.
  expect(calls.find((c) => c.path.endsWith("/plan"))!.body).toEqual({ input: { network: "office", name: "phone", hosts: [hostIdOf("web-1")] } })
  expect(document.body.textContent).toContain(key)
  expect(cached()).not.toContain(key)

  await user.click(screen.getByRole("button", { name: "Done" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(cached()).not.toContain(key)
  expect(document.body.innerHTML).not.toContain(key)
})
