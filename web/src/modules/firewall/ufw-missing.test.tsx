import { screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { MISSING } from "@/test/missing-programs"
import { makeHost, makePlan, memberSession, renderWithProviders, stubFetch } from "@/test/utils"
import { FirewallUnavailable } from "./ufw-missing"

const system = { id: "system", version: 1, enabled: true, available: true, reason: null, checkedAt: null }

const render = (host = makeHost({ modules: [system] }), options = {}) => renderWithProviders(<FirewallUnavailable host={host} reason={MISSING.firewall} />, options)

test("a host without UFW offers its install through a reviewed change", async () => {
  const calls = stubFetch({
    "GET /api/v1/hosts/h1/modules/system/availability": { body: { module: "system", available: true, reason: null, actions: [] } },
    "POST /api/v1/hosts/h1/actions/system.packages.install/v1/plan": { body: makePlan("system.packages.install", { hostId: "h1" }) },
  })
  render()
  expect(screen.getByText("UFW is not installed")).toBeTruthy()
  await userEvent.setup().click(screen.getByRole("button", { name: "Install UFW" }))
  expect(await screen.findByRole("dialog", { name: "Install UFW" })).toBeTruthy()
  await screen.findByRole("button", { name: "Apply" })
  expect(calls.find((c) => c.path.endsWith("/plan"))?.body).toEqual({ input: { names: ["ufw"] } })
  vi.unstubAllGlobals()
})

test("nobody is offered an install that he cannot ask for", () => {
  const { unmount } = render(undefined, { session: memberSession("read"), hostScope: "read" })
  expect(screen.queryByRole("button")).toBeNull()
  unmount()
  render(makeHost({ modules: [{ ...system, enabled: false }] }))
  expect(screen.queryByRole("button")).toBeNull()
})

test("another reason is shown as the host gives it", () => {
  renderWithProviders(<FirewallUnavailable host={makeHost()} reason="UFW 0.30 is older than 0.35" />)
  expect(screen.getByText("Firewall is unavailable on this host")).toBeTruthy()
  expect(screen.getByText("UFW 0.30 is older than 0.35")).toBeTruthy()
})
