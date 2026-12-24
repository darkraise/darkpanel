import { screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test } from "vitest"
import { axe } from "vitest-axe"
import { renderWithProviders, stubFetch } from "@/test/utils"
import { fwStatus } from "./fixtures"
import { StatusBanners, StatusSummary } from "./status-panel"

test("shows the configured and the loaded state side by side", async () => {
  renderWithProviders(<StatusSummary status={fwStatus()} />)
  const configured = within(screen.getByRole("region", { name: "Configured state" }))
  configured.getByText("Enabled at boot")
  configured.getByRole("img", { name: "Inbound: deny" })
  configured.getByRole("img", { name: "Outbound: allow" })
  configured.getByRole("img", { name: "Routed: deny" })
  configured.getByLabelText("Logging: low")
  configured.getByLabelText("IPv6: Yes")
  const loaded = within(screen.getByRole("region", { name: "Loaded state" }))
  loaded.getByLabelText("iptables variant: nft")
  loaded.getByLabelText("IPv6 rules: Read")
  loaded.getByLabelText("Chains loaded: 2")
  loaded.getByText("In sync")
  expect(loaded.queryByLabelText("net/ipv4/ip_forward: 0")).toBeNull()
  await userEvent.setup().click(loaded.getByRole("button", { name: /^\d+ kernel settings$/ }))
  loaded.getByLabelText("net/ipv4/ip_forward: 0")
  loaded.getByLabelText("net/ipv4/conf/all/rp_filter: 2")
  expect(screen.getByText("Active").textContent).toBe("Active")
})

describe("fail2ban neighbour", () => {
  test("a fail2ban neighbour shows its banned addresses in the loaded state", () => {
    renderWithProviders(<StatusSummary status={fwStatus({ neighbours: [{ kind: "fail2ban", banned: 3 }] })} />)
    const loaded = within(screen.getByRole("region", { name: "Loaded state" }))
    expect(loaded.getByText("fail2ban: 3 banned addresses")).toBeTruthy()
  })

  test("one ban reads in the singular and no neighbour shows no line", () => {
    const { unmount } = renderWithProviders(<StatusSummary status={fwStatus({ neighbours: [{ kind: "fail2ban", banned: 1 }] })} />)
    expect(screen.getByText("fail2ban: 1 banned address")).toBeTruthy()
    unmount()
    renderWithProviders(<StatusSummary status={fwStatus()} />)
    expect(screen.queryByText(/^fail2ban:/)).toBeNull()
  })
})

test("an inactive firewall says so", () => {
  renderWithProviders(<StatusSummary status={fwStatus({ active: false })} />)
  expect(screen.getByText("Inactive").textContent).toBe("Inactive")
})

test("a supported host in sync shows no banner", () => {
  stubFetch({})
  renderWithProviders(<StatusBanners hostId="h1" status={fwStatus()} />)
  expect(screen.queryByRole("alert")).toBeNull()
  expect(screen.queryByText("Out of sync")).toBeNull()
})

test("an unsupported configuration is a banner naming every reason", () => {
  stubFetch({})
  renderWithProviders(
    <StatusBanners hostId="h1" status={fwStatus({ supported: false, inSync: false, unsupported: ["/etc/ufw/before.init is executable", "MANAGE_BUILTINS=yes"] })} />,
  )
  const alert = screen.getByRole("alert")
  expect(within(alert).getByText("Unsupported configuration").textContent).toBe("Unsupported configuration")
  expect(within(within(alert).getByRole("list", { name: "Unsupported configuration reasons" })).getAllByRole("listitem").map((li) => li.textContent)).toEqual([
    "/etc/ufw/before.init is executable",
    "MANAGE_BUILTINS=yes",
  ])
  expect(screen.queryByText("Out of sync")).toBeNull()
})

test("an out-of-sync host names the differing chains and offers a repair", async () => {
  const calls = stubFetch({
    "GET /api/v1/hosts/h1/modules/firewall/availability": {
      body: { module: "firewall", available: true, reason: null, actions: [{ name: "firewall.state.repair", available: true, reason: null }] },
    },
    "POST /api/v1/hosts/h1/actions/firewall.state.repair/v1/plan": {
      body: { planId: "p1", hostId: "h1", action: "firewall.state.repair", version: 1, inputHash: "h", diff: [{ op: "+", text: "load ufw-user-input" }], guards: [], expiresAt: "2026-10-24T09:00:00Z", confirmation: null },
    },
  })
  renderWithProviders(
    <StatusBanners
      hostId="h1"
      status={fwStatus({
        inSync: false,
        outOfSync: [
          { family: "v4", table: "filter", chain: "ufw-user-input", onlyLoaded: ["-A ufw-user-input -s 192.0.2.98/32 -j ACCEPT"] },
          { family: "v6", table: "filter", chain: "ufw6-user-input", orderDiffers: true },
          { family: "inet", table: "darkpanel_docker", chain: "gate" },
        ],
      })}
    />,
  )
  const banner = screen.getByText("Out of sync").closest<HTMLElement>("[role=status]")
  if (banner === null) throw new Error("the out-of-sync banner has no status role")
  expect(within(within(banner).getByRole("list", { name: "Differing chains" })).getAllByRole("listitem").map((li) => li.textContent)).toEqual([
    "v4 filter ufw-user-input",
    "v6 filter ufw6-user-input",
    "inet darkpanel_docker gate",
  ])
  await userEvent.setup().click(within(banner).getByRole("button", { name: "Repair" }))
  const dialog = await screen.findByRole("dialog")
  expect((await within(dialog).findByLabelText("Planned changes")).textContent).toBe("+ load ufw-user-input")
  expect(calls.find((c) => c.path.endsWith("/plan"))?.body).toEqual({ input: {} })
  expect(within(dialog).getByLabelText("Revert after (seconds)")).toBeTruthy()
})

test("a sync that could not be checked says why", () => {
  stubFetch({})
  renderWithProviders(<StatusBanners hostId="h1" status={fwStatus({ inSync: false, syncError: "firewall: predict: no ufw-user-input chain" })} />)
  expect(screen.getByText(/Could not check the loaded rules/).textContent).toBe(
    "Could not check the loaded rules against UFW's files, so only a repair is allowed: firewall: predict: no ufw-user-input chain",
  )
  expect(screen.queryByRole("list", { name: "Differing chains" })).toBeNull()
})

test("the banners and the summary have no accessibility violations", async () => {
  stubFetch({})
  const { container } = renderWithProviders(
    <>
      <StatusBanners hostId="h1" status={fwStatus({ inSync: false, outOfSync: [{ family: "v4", table: "filter", chain: "ufw-user-input" }] })} />
      <StatusSummary status={fwStatus()} />
    </>,
  )
  expect(await axe(container)).toHaveNoViolations()
})
