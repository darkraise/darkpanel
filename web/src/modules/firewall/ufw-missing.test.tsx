import { screen } from "@testing-library/react"
import { expect, test } from "vitest"
import { MISSING } from "@/test/missing-programs"
import { makeHost, memberSession, renderWithProviders } from "@/test/utils"
import { FirewallUnavailable } from "./ufw-missing"

const system = { id: "system", version: 1, enabled: true, available: true, reason: null, checkedAt: null }

test("a host without UFW leads to its packages", () => {
  renderWithProviders(<FirewallUnavailable host={makeHost({ modules: [system] })} reason={MISSING.firewall} />)
  expect(screen.getByText("UFW is not installed")).toBeTruthy()
  expect(screen.getByRole("link", { name: "Open packages" }).getAttribute("href")).toBe("/hosts/h1/system/packages")
})

test("nobody is led to packages that he cannot install", () => {
  const { unmount } = renderWithProviders(<FirewallUnavailable host={makeHost({ modules: [system] })} reason={MISSING.firewall} />, { session: memberSession("read"), hostScope: "read" })
  expect(screen.queryByRole("link", { name: "Open packages" })).toBeNull()
  unmount()
  renderWithProviders(<FirewallUnavailable host={makeHost({ modules: [{ ...system, enabled: false }] })} reason={MISSING.firewall} />)
  expect(screen.queryByRole("link", { name: "Open packages" })).toBeNull()
})

test("another reason is shown as the host gives it", () => {
  renderWithProviders(<FirewallUnavailable host={makeHost()} reason="UFW 0.30 is older than 0.35" />)
  expect(screen.getByText("Firewall is unavailable on this host")).toBeTruthy()
  expect(screen.getByText("UFW 0.30 is older than 0.35")).toBeTruthy()
})
