import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test } from "vitest"
import type { Scope } from "@/api/types"
import { servers } from "@/modules/headscale/fixtures"
import { SignInSettingsPage } from "@/pages/sign-in-settings"
import { makeHost, makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { statusLoggedOut, statusRunning } from "./fixtures"
import { NodeControls } from "./node-controls"
import type { TailscaleStatus } from "./types"

// Whoever runs the control server of a host decides on its network. These are the places that
// name it.

const STATUS = "GET /api/v1/hosts/h1/resources/tailscale/status"
const HEADSCALE = servers.fine.server.url
const at = (controlServer: string): TailscaleStatus => ({ ...statusRunning, controlServer })
const signedOut: TailscaleStatus = { ...statusLoggedOut, controlServer: HEADSCALE }

describe("the field that names one", () => {
  const FIELD = "Control server (optional)"
  const LOGIN = "tailscale.node.login"

  function show(status: TailscaleStatus, hostScope: Scope = "admin") {
    const calls = stubFetch({ [`POST /api/v1/hosts/h1/actions/${LOGIN}/v1/plan`]: { body: makePlan(LOGIN, { hostId: "h1" }) } })
    renderWithProviders(<NodeControls hostId="h1" status={status} />, { hostScope })
    return calls
  }

  test("goes with the key", async () => {
    const calls = show(statusLoggedOut)
    const user = userEvent.setup()
    await user.type(screen.getByLabelText("Auth key"), "hskey-auth-example")
    await user.type(screen.getByLabelText(FIELD), ` ${HEADSCALE} `)
    await user.click(screen.getByRole("button", { name: "Log in" }))
    await waitFor(() => expect(calls.find((c) => c.path.endsWith("/plan"))?.body).toEqual({ input: { authKey: "hskey-auth-example", loginServer: HEADSCALE } }))
  })

  test("is for admins", () => {
    show(statusLoggedOut, "operate")
    expect(screen.getByLabelText("Auth key")).toBeTruthy()
    expect(screen.queryByLabelText(FIELD)).toBeNull()
  })

  const STORED = "Empty means hs.example.com, or Tailscale for a key of Tailscale."
  test.each([
    ["at Tailscale's", statusRunning, "Empty means Tailscale."],
    ["whose older agent does not tell", { ...statusRunning, controlServer: undefined }, "Empty means Tailscale."],
    ["at another", at(HEADSCALE), STORED],
    ["that was signed out at another", signedOut, STORED],
  ])("says what an empty one means on a host %s", (_, status, said) => {
    show(status)
    expect(document.getElementById(screen.getByLabelText(FIELD).getAttribute("aria-describedby")!)!.textContent).toBe(said)
  })
})

describe("the card of sign-in by Tailscale identity", () => {
  test.each([
    ["in the network of a Headscale server", at(HEADSCALE), true],
    ["in a tailnet of Tailscale", statusRunning, false],
    ["signed out, though its Tailscale names that server still", signedOut, false],
  ])("says who names the users when the controller's host is %s", async (_, status, said) => {
    const calls = stubFetch({
      [STATUS]: { body: status },
      "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [makeHost({ isLocal: true })] } } },
      "POST /api/v1/actions/auth.settings.get/v1/read": { body: { output: { oidc: null, tailscale: { enabled: true, requireTotp: true } } } },
      "GET /api/v1/controller/listeners": { body: { tailscaleBound: true, message: "" } },
    })
    const { client } = renderWithProviders(<SignInSettingsPage />)
    const card = within(await screen.findByRole("region", { name: "Tailscale identity" }))
    await waitFor(() => expect(calls.some((c) => STATUS.endsWith(c.path))).toBe(true))
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(card.queryByText("This host is in the network of hs.example.com.") !== null).toBe(said)
    expect(card.queryByText("Its admin can name users freely, so sign-in by identity is refused.") !== null).toBe(said)
  })
})
