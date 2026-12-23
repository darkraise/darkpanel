import { act, fireEvent, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { QueryClient } from "@tanstack/react-query"
import { BrowserRouter, Route, Routes } from "react-router"
import { expect, test, vi } from "vitest"
import type { Change } from "@/api/types"
import { Providers } from "@/providers"
import { makeChange, makePlan, renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { DeviceConfig } from "./device-config"
import { devicesAdded, hostIdOf, networks } from "./fixtures"
import { NetworkPage } from "./network-page"

const ADD = "wireguard.device.add"
const LOST = "The device was added, but its configuration did not arrive. Remove it and add it again."

// addPhone adds the device phone on the page of a network with one host.
async function addPhone(apply: StubHandler, over: Record<string, StubHandler> = {}) {
  const calls = stubFetch({
    "POST /api/v1/actions/wireguard.network.get/v1/read": { body: { output: networks.oneHost } },
    [`POST /api/v1/actions/${ADD}/v1/plan`]: { body: makePlan(ADD) },
    [`POST /api/v1/actions/${ADD}/v1/apply`]: apply,
    ...over,
  })
  const { client } = renderWithProviders(
    <Routes>
      <Route path="/wireguard/:network" element={<NetworkPage />} />
    </Routes>,
    { path: "/wireguard/office" },
  )
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Add device" }))
  await user.type(screen.getByLabelText("Name"), "phone")
  await user.click(screen.getByRole("button", { name: "Review change" }))
  await user.click(await screen.findByRole("button", { name: "Apply" }))
  return { calls, client, user }
}

test("the private key of a new device is on the page only, and gone with its dialog", async () => {
  const config = devicesAdded.oneHost.config
  const key = /PrivateKey = (.*)/.exec(config)![1]!
  const { calls, client, user } = await addPhone({ body: makeChange(ADD, devicesAdded.oneHost) })
  const cached = () => JSON.stringify([client.getQueryCache().getAll().map((q) => [q.queryKey, q.state]), client.getMutationCache().getAll().map((m) => m.state)])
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

// What the controller keeps of the change has no configuration any more.
const kept = makeChange(ADD, { ...devicesAdded.oneHost, config: "[redacted]" })

test("a configuration whose answer was lost is said to be lost, not shown as its placeholder", async () => {
  let answer: StubHandler = () => Promise.reject(new TypeError("Failed to fetch"))
  const { user } = await addPhone((call) => (typeof answer === "function" ? answer(call) : answer))
  await screen.findByRole("alert")
  answer = { body: kept }
  await user.click(screen.getByRole("button", { name: "Apply" }))
  expect((await screen.findByRole("dialog", { name: "Configuration of phone" })).textContent).toContain(LOST)
  expect(document.body.textContent).not.toContain("[redacted]")
  expect(screen.queryByRole("img", { name: /^QR code/ })).toBeNull()
})

test("a change that still runs at its answer is followed to its end, also when its dialog was closed", async () => {
  const running: Change = { ...kept, state: "applying", output: null }
  let now = running
  const { client, user } = await addPhone({ body: running }, { "GET /api/v1/changes/c1": () => ({ body: now }) })
  await screen.findByRole("group", { name: "Applied change" })
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  now = kept
  await act(() => client.invalidateQueries())
  expect((await screen.findByRole("dialog", { name: "Configuration of phone" })).textContent).toContain(LOST)
})

test("Back and a reload ask before the configuration is lost", async () => {
  window.history.replaceState(null, "", "/wireguard")
  window.history.pushState({ idx: 1 }, "", "/wireguard/office")
  const closed = vi.fn()
  render(
    <BrowserRouter>
      <Providers client={new QueryClient()}>
        <Routes>
          <Route path="/wireguard/office" element={<DeviceConfig network="office" device={{ name: "phone", ownKey: false, config: devicesAdded.oneHost.config }} onRemove={() => undefined} onClose={closed} />} />
          <Route path="*" element={<p>Another page</p>} />
        </Routes>
      </Providers>
    </BrowserRouter>,
  )
  const user = userEvent.setup()
  await screen.findByRole("dialog", { name: "Configuration of phone" })
  expect(fireEvent(window, new Event("beforeunload", { cancelable: true }))).toBe(false)

  for (let i = 0; i < 2; i++) {
    act(() => window.history.back())
    await screen.findByRole("alertdialog", { name: "Close without saving?" })
    await waitFor(() => expect(window.location.pathname).toBe("/wireguard/office"))
    expect(screen.queryByText("Another page")).toBeNull()
    await user.click(screen.getByRole("button", { name: "Keep open" }))
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull())
  }
  expect(closed).not.toHaveBeenCalled()
})
