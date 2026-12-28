import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Cable } from "lucide-react"
import { expect, test } from "vitest"
import { makeHost, makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { ModuleOff } from "./module-off"

test("turning a module on names it as its tab does", async () => {
  const calls = stubFetch({ "POST /api/v1/actions/core.module.enable/v1/plan": { body: makePlan("core.module.enable") } })
  renderWithProviders(<ModuleOff host={makeHost()} entry={{ id: "wireguard", label: "WireGuard", icon: Cable, off: { allows: "Turning it on lets Darkpanel keep this host's networks.", stops: "Its networks go on as they are." } }} />)
  await userEvent.setup().click(screen.getByRole("button", { name: "Enable" }))
  expect(await screen.findByRole("dialog", { name: "Enable WireGuard on web-1" })).toBeTruthy()
  await waitFor(() => expect(calls.map((c) => c.body)).toEqual([{ input: { hostId: "h1", moduleId: "wireguard" } }]))
})
