import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import { expectNoAxeViolations, focusedName, tabSequence } from "@/test/a11y"
import { makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { DockerPanel } from "./docker-panel"
import { dockerStates, type DockerState } from "./fixtures"

const OPENER = "How to change the backend"

async function open(state: DockerState) {
  stubFetch({
    "GET /api/v1/hosts/h1/resources/firewall/docker": { body: dockerStates[state] },
    "GET /api/v1/hosts/h1/modules/firewall/availability": { body: { module: "firewall", available: true, reason: null, actions: [] } },
    "POST /api/v1/hosts/h1/actions/firewall.docker.repair/v1/plan": { body: makePlan("firewall.docker.repair", { hostId: "h1" }) },
  })
  renderWithProviders(<DockerPanel hostId="h1" ufwOn />)
  const user = userEvent.setup()
  const opener = await screen.findByRole("button", { name: OPENER })
  opener.focus()
  await user.keyboard("{Enter}")
  return { user, guide: await screen.findByRole("dialog", { name: "Change Docker's firewall backend" }) }
}

test.each<[state: DockerState, seen: RegExp]>([
  ["nextNftables", /^Turn forwarding on, now/],
  ["prepared", /^Turn forwarding on, now/],
  ["offAtBoot", /^Turn forwarding on, now/],
  ["nextAgainst", /^To stay on iptables, take/],
  ["notStarting", /^Restart Docker\. Containers/],
  ["nftables", /^Restart Docker\. Containers/],
  ["off", /^Turn on UFW and the integration first/],
  ["oldDocker", /^Docker 29.10.0 or later/],
  ["foreignTable", /^Another program's nftables table/],
])("the guide of %s passes the axe checks", async (state, seen) => {
  const { guide } = await open(state)
  expect(within(guide).getByText(seen)).toBeTruthy()
  await expectNoAxeViolations(guide)
})

test("the guide opens on its title, Tab goes from command to command, and Escape leads back", async () => {
  const { user } = await open("nextNftables")
  await waitFor(() => expect(focusedName()).toBe("Change Docker's firewall backend"))
  expect(await tabSequence(user, 8)).toEqual(["Copy: Turn forwarding on", "Copy: Check the file", "Prepare now", "Copy: Restart Docker", "Copy: Check the file", "Close", "Close", "Copy: Turn forwarding on"])
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(focusedName()).toBe(OPENER)
})

test("Prepare now closes the guide first, and the focus comes back to what opened it", async () => {
  const { user, guide } = await open("nextNftables")
  within(guide).getByRole("button", { name: "Prepare now" }).focus()
  await user.keyboard("{Enter}")
  const change = await screen.findByRole("dialog", { name: "Load Darkpanel's table for Docker" })
  await within(change).findByLabelText("Planned changes")
  await waitFor(() => expect(screen.getAllByRole("dialog")).toEqual([change]))
  expect(change.contains(document.activeElement)).toBe(true)
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(focusedName()).toBe(OPENER)
})
