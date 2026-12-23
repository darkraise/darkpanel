import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { describe, expect, test } from "vitest"
import type { Scope } from "@/api/types"
import { serverLists, servers } from "@/modules/headscale/fixtures"
import type { Server } from "@/modules/headscale/types"
import { SignInSettingsPage } from "@/pages/sign-in-settings"
import { makeHost, makePlan, renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { statusLoggedOut, statusRunning } from "./fixtures"
import { NodeControls } from "./node-controls"
import TailscaleRoutes from "./routes"
import type { TailscaleStatus } from "./types"

// Whoever runs the control server of a host decides on its network. These are the places that
// name it, and that offer another one.

const STATUS = "GET /api/v1/hosts/h1/resources/tailscale/status"
const LIST = "POST /api/v1/actions/headscale.server.list/v1/read"
const { server } = servers.fine
const HEADSCALE = server.url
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

describe("the Tailscale tab", () => {
  function show(status: TailscaleStatus, list: Server[], hostScope: Scope = "admin") {
    const answer: StubHandler = { body: { output: { servers: list } } }
    const calls = stubFetch({ [STATUS]: { body: status }, [LIST]: answer })
    renderWithProviders(
      <Routes>
        <Route path="/hosts/:hostId/tailscale/*" element={<TailscaleRoutes hostId="h1" />} />
      </Routes>,
      { path: "/hosts/h1/tailscale", hostScope },
    )
    return () => calls.some((c) => LIST.endsWith(c.path))
  }
  // A host that was broken into can say that it runs the server of another one's name.
  const claimed: Server = { ...server, hostId: "h-claims", host: "a-claims", recorded: false }

  test.each<[string, string, Scope, Server[], string, string | undefined]>([
    ["Tailscale", "https://controlplane.tailscale.com", "admin", [server], "Tailscale", undefined],
    ["a server of somebody else", "https://hs.other.example", "admin", [server], "hs.other.example", undefined],
    ["one that was deployed from here, with a link to it", HEADSCALE, "admin", [claimed, server], "hs.example.com", `/headscale/${server.hostId}`],
    ["one that only its host tells of", HEADSCALE, "admin", [claimed], "hs.example.com", undefined],
    ["one, for who is no admin", HEADSCALE, "operate", [server], "hs.example.com", undefined],
  ])("names the control server: %s", async (_, controlServer, hostScope, list, name, to) => {
    const asked = show(at(controlServer), list, hostScope)
    const fact = await screen.findByText("Control server")
    if (hostScope === "admin") await waitFor(() => expect(asked()).toBe(true))
    await waitFor(() => expect(within(fact.parentElement!).queryByRole("link")?.getAttribute("href")).toBe(to))
    expect(fact.parentElement!.lastElementChild!.textContent).toBe(name)
    // Which host runs a server is for admins to know.
    if (hostScope !== "admin") expect(asked()).toBe(false)
  })

  const lab: Server = { ...server, hostId: "h-lab", host: "lab-1", domain: "lab.example.com", url: "https://lab.example.com" }
  test.each<[string, TailscaleStatus, Scope, Server[], string[]]>([
    ["the one server by its name", statusLoggedOut, "admin", [server], ["Join hs.example.com"]],
    ["several as one button", statusLoggedOut, "admin", [server, lab], ["Join a Headscale network"]],
    ["none that only its host tells of", statusLoggedOut, "admin", [claimed], []],
    ["none for data that was kept", statusLoggedOut, "admin", serverLists.onlyKept.servers, []],
    ["none to who is no admin", statusLoggedOut, "operate", [server], []],
    ["none to a host that is in a network", statusRunning, "admin", [server], []],
  ])("offers a host to join %s", async (_, status, hostScope, list, offered) => {
    const asked = show(status, list, hostScope)
    await screen.findByRole("status", { name: /^Node state: / })
    if (hostScope === "admin") await waitFor(() => expect(asked()).toBe(true))
    await waitFor(() => expect(screen.queryAllByRole("button", { name: /^Join (hs|lab|a Headscale)/ }).map((b) => b.textContent)).toEqual(offered))
  })
})
