import { screen, waitFor, within } from "@testing-library/react"
import { Route, Routes } from "react-router"
import { expect, test } from "vitest"
import { renderWithProviders, stubFetch } from "@/test/utils"
import { networks } from "./fixtures"
import { NetworkPage } from "./network-page"
import type { NetworkDetails } from "./types"

function show(details: NetworkDetails) {
  stubFetch({ "POST /api/v1/actions/wireguard.network.get/v1/read": { body: { output: details } } })
  renderWithProviders(
    <Routes>
      <Route path="/wireguard/:network" element={<NetworkPage />} />
    </Routes>,
    { path: "/wireguard/office" },
  )
}

// reached is what the page says of who may reach what, with the exceptions its tip lists.
async function reached(who: "Hosts" | "Devices"): Promise<string[]> {
  const facts = within(await screen.findByRole("group", { name: "About the network" }))
  const fact = facts.getByLabelText(new RegExp(`^${who} reach: `)).getAttribute("aria-label")!.replace(`${who} reach: `, "")
  const tip = facts.queryByRole("button", { name: `Where ${who.toLowerCase()} reach something else` })
  if (tip === null) return [fact]
  tip.focus()
  const list = await screen.findByRole("tooltip")
  const lines = within(list).getAllByRole("listitem").map((l) => l.textContent)
  tip.blur()
  await waitFor(() => expect(screen.queryByRole("tooltip")).toBeNull())
  return [fact, ...lines]
}

test("Hosts reach and Devices reach name each host that lets in something else than the network says", async () => {
  show(networks.exceptions)
  expect(await reached("Hosts")).toEqual([
    "open ports only, with 5 exceptions",
    "web-1: also the ports its containers publish",
    "web-2: every port, by another rule",
    "web-3: every port, its firewall is off",
    "web-4: every port it leaves open, Darkpanel manages no firewall there",
    "home-1: every port, its firewall is off",
  ])
  // The phone has web-1 and web-2 only.
  expect(await reached("Devices")).toEqual(["open ports only, with 1 exception", "web-1: also the ports its containers publish"])
})

test("a deleted rule is an exception where every port shall be open", async () => {
  show(networks.ruleDeleted)
  expect(await reached("Hosts")).toEqual(["every port of each other, with 1 exception", "web-3: not every port, the rule was deleted"])
  expect(await reached("Devices")).toEqual(["every port of their hosts, with 1 exception", "web-3: not every port, the rule was deleted"])
})
