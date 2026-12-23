import { screen, waitFor } from "@testing-library/react"
import { expect, test } from "vitest"
import { field, ok, onController, onHost, press, showHeadscale, type, WEB_1, WITHOUT } from "@/test/headscale-stubs"
import { makeChange, makePlan } from "@/test/utils"
import { behindOwn, deployPlan, empties, hostIdOf, servers } from "./fixtures"

const REMOVE = "headscale.server.remove"

// Whoever broke into the host of a server must not reach another host through its page.
test("a host that says it is another one changes neither where the page sends its changes nor what the controller knows", async () => {
  const own = behindOwn(servers.fine)
  const lie = { ...own.status, hostId: hostIdOf("web-2"), host: "web-2", online: false, off: true, recorded: false, updateAvailable: "9.9.9", error: "the API key was not renewed: no", public: { state: "dns", detail: "", checkedAt: null } }
  const { calls } = showHeadscale(`/headscale/${WEB_1}`, {
    [onController("headscale.server.list")]: ok({ servers: [own.server] }),
    [onHost("headscale.server.status")]: ok(lie),
    ...Object.fromEntries(["web-1", "web-2"].map((host) => [onHost(REMOVE, "plan", host), { body: makePlan(REMOVE) }])),
  })
  await waitFor(() => expect(calls.some((c) => c.path.includes("headscale.server.status"))).toBe(true))
  await screen.findByLabelText("Relays: Tailscale's")
  expect(screen.getByText("Running")).toBeTruthy()
  expect(screen.queryAllByRole("note")).toEqual([])
  expect(screen.getByRole("link", { name: "web-1" }).getAttribute("href")).toBe(`/hosts/${WEB_1}`)
  await press("Actions for hs.example.com")
  expect(screen.queryByRole("menuitem", { name: /^Update/ })).toBeNull()
  await press("Remove", "menuitem")
  await press("Review change")
  await waitFor(() => expect(calls.filter((c) => c.path.endsWith("/plan")).map((c) => c.path)).toEqual([`/api/v1/hosts/${WEB_1}/actions/${REMOVE}/v1/plan`]))
})

test("a server that was just deployed is not called missing by what was read before", async () => {
  let deployed = false
  const change = makeChange("headscale.server.deploy", { url: "https://hs.example.com" }, { class: "composite" })
  showHeadscale("/headscale", {
    ...WITHOUT,
    // A host takes a moment to answer.
    [onHost("headscale.server.status")]: () => (deployed ? new Promise(() => {}) : ok(empties.none)),
    [onController("headscale.server.deploy", "plan")]: { body: deployPlan },
    [onController("headscale.server.deploy", "apply")]: () => {
      deployed = true
      return { status: 202, body: { ...change, state: "applying", output: null } }
    },
    "GET /api/v1/changes/c1": { body: change },
    "GET /api/v1/changes/c1/steps": { body: { steps: [] } },
  })
  await screen.findByText("No Headscale server")
  await press("Deploy server")
  await waitFor(() => expect(field("Host").textContent).toBe("web-1"))
  await type("Server name", "hs.example.com")
  await press("Review change")
  await press("Apply")
  await screen.findByRole("link", { name: "All servers" })
  expect(await screen.findByRole("status", { name: "Loading the server" })).toBeTruthy()
  expect(screen.queryByText("web-1 runs no Headscale server.")).toBeNull()
})
