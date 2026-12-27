import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { HOSTS_QUERY_KEY, ROLLOUTS_QUERY_KEY } from "@/api/client"
import { makeChange, makeHost, makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { UpdateNowButton, releaseError } from "./update-now-dialog"

const PLAN = "POST /api/v1/actions/core.update.rollout/v1/plan"
const APPLY = "POST /api/v1/actions/core.update.rollout/v1/apply"

test("UX-7: releaseError accepts semantic versions and refuses the rest", () => {
  for (const version of ["1.2.3", "0.0.1", "1.0.0-beta.1"]) expect(releaseError({ version, channel: "beta" })).toBeUndefined()
  for (const version of ["", "v1.2.3", "1.2", "01.2.3", "1.2.3-"]) expect(releaseError({ version, channel: "stable" })).toBe("Enter a version such as 1.2.3.")
})

test("a pre-release is refused on Stable, where none is ever published", async () => {
  const calls = stubFetch({ [PLAN]: { body: makePlan("core.update.rollout") } })
  renderWithProviders(<UpdateNowButton host={makeHost({ id: "h1" })} />)
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Update now" }))
  await user.type(screen.getByLabelText("Version"), "1.0.0-rc.8{Enter}")
  screen.getByText("1.0.0-rc.8 is a pre-release: choose Beta.")
  expect(calls).toHaveLength(0)
  await user.click(screen.getByRole("radio", { name: "Beta" }))
  expect(screen.queryByText("1.0.0-rc.8 is a pre-release: choose Beta.")).toBeNull()
  expect(screen.getByLabelText("Version").getAttribute("aria-invalid")).toBe("false")
  await user.click(screen.getByRole("button", { name: "Review change" }))
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/plan"))?.body).toEqual({ input: { hosts: ["h1"], version: "1.0.0-rc.8", channel: "beta" } }))
})

test("UX-7: update now plans a one-host rollout and links to the rollouts page", async () => {
  const calls = stubFetch({
    [PLAN]: { body: makePlan("core.update.rollout") },
    [APPLY]: { body: makeChange("core.update.rollout", { id: "r1" }) },
  })
  const { client } = renderWithProviders(<UpdateNowButton host={makeHost({ id: "h1" })} />)
  const invalidate = vi.spyOn(client, "invalidateQueries")
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Update now" }))
  await user.type(screen.getByLabelText("Version"), "1.2.3")
  await user.click(screen.getByRole("radio", { name: "Beta" }))
  await user.click(screen.getByRole("button", { name: "Review change" }))
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  await within(dialog).findByText("Completed")
  await user.keyboard("{Escape}")
  expect((await screen.findByRole("link", { name: "Follow the rollout" })).getAttribute("href")).toBe("/rollouts")
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ROLLOUTS_QUERY_KEY })
  expect(calls.find((c) => c.path.endsWith("/plan"))?.body).toEqual({ input: { hosts: ["h1"], version: "1.2.3", channel: "beta" } })
})

test("UX-7, UX-11: a bad version is refused by the field and keeps focus there", async () => {
  const calls = stubFetch({})
  renderWithProviders(<UpdateNowButton host={makeHost()} />)
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Update now" }))
  await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Version")))
  await user.type(screen.getByLabelText("Version"), "v2{Enter}")
  screen.getByText("Enter a version such as 1.2.3.")
  expect(document.activeElement).toBe(screen.getByLabelText("Version"))
  expect(calls).toHaveLength(0)
})

test("update now names the version that runs and where the newer ones are", async () => {
  stubFetch({})
  renderWithProviders(<UpdateNowButton host={makeHost({ agentVersion: "1.2.0" })} />)
  await userEvent.click(screen.getByRole("button", { name: "Update now" }))
  screen.getByText("It runs 1.2.0 now. The update runs as a rollout of this one host.")
  expect(screen.getByRole("link", { name: "releases page" }).getAttribute("href")).toBe("https://github.com/Darkraise/darkpanel/releases")
})

test("UX-7: update now shows only for an enrolled host", () => {
  renderWithProviders(<UpdateNowButton host={makeHost({ state: "pending" })} />)
  expect(screen.queryByRole("button", { name: "Update now" })).toBeNull()
})

test("UX-11: Escape closes the form and returns focus to Update now", async () => {
  stubFetch({})
  renderWithProviders(<UpdateNowButton host={makeHost({ id: "h1" })} />)
  const user = userEvent.setup()
  const button = screen.getByRole("button", { name: "Update now" })
  await user.click(button)
  await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Version")))
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  await waitFor(() => expect(document.activeElement).toBe(button))
})

test("UX-7: a failed update neither links to the rollout nor refreshes", async () => {
  stubFetch({
    [PLAN]: { body: makePlan("core.update.rollout") },
    [APPLY]: { body: makeChange("core.update.rollout", null, { state: "failed", error: { code: "change.failed", message: "The controller refused the change." } }) },
  })
  const { client } = renderWithProviders(<UpdateNowButton host={makeHost({ id: "h1" })} />)
  const invalidate = vi.spyOn(client, "invalidateQueries")
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Update now" }))
  await user.type(screen.getByLabelText("Version"), "1.2.3")
  await user.click(screen.getByRole("button", { name: "Review change" }))
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  await within(dialog).findByText("Failed")
  expect(screen.queryByRole("link", { name: "Follow the rollout" })).toBeNull()
  expect(invalidate).not.toHaveBeenCalled()
})

test("the form starts with the controller's version for an agent behind it, and empty for any other", async () => {
  stubFetch({})
  const own = makeHost({ id: "h0", isLocal: true, agentVersion: "1.0.0-rc.12.1" })
  const user = userEvent.setup()
  const { client } = renderWithProviders(
    <>
      <UpdateNowButton host={makeHost({ id: "h1", name: "old", agentVersion: "1.0.0-rc.11" })} label="Update old" />
      <UpdateNowButton host={makeHost({ id: "h2", name: "same", agentVersion: "1.0.0-rc.12.1" })} label="Update same" />
    </>,
  )
  act(() => client.setQueryData(HOSTS_QUERY_KEY, { hosts: [own] }))
  for (const [name, version, beta] of [["Update old", "1.0.0-rc.12.1", "true"], ["Update same", "", "false"]] as const) {
    await user.click(screen.getByRole("button", { name }))
    expect((screen.getByLabelText<HTMLInputElement>("Version")).value).toBe(version)
    expect(screen.getByRole("radio", { name: "Beta" }).getAttribute("aria-checked")).toBe(beta)
    await user.click(screen.getByRole("button", { name: "Cancel" }))
    const discard = screen.queryByRole("button", { name: /^Discard/ })
    if (discard !== null) await user.click(discard)
  }
})
