import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"
import type { Rollout } from "@/api/types"
import { makeChange, makeHost, makePlan, memberSession, noHostYet, renderWithProviders, stubFetch } from "@/test/utils"
import { RolloutsPage } from "./rollouts"

const ROLLOUTS = "POST /api/v1/actions/core.update.rollouts/v1/read"
const HOSTS = "POST /api/v1/actions/core.host.list/v1/read"
const CANCEL_PLAN = "POST /api/v1/actions/core.update.rollout-cancel/v1/plan"
const CANCEL_APPLY = "POST /api/v1/actions/core.update.rollout-cancel/v1/apply"

function rollout(over: Partial<Rollout> = {}): Rollout {
  return {
    id: "r1", version: "1.2.3", channel: "stable", state: "running", error: null,
    createdAt: "2026-11-11T08:00:00Z", updatedAt: "2026-11-11T08:01:00Z",
    hosts: [
      { hostId: "h1", position: 0, state: "committed", planId: null, operationId: null, error: null },
      { hostId: "gone", position: 1, state: "updating", planId: null, operationId: null, error: null },
    ],
    ...over,
  }
}

afterEach(() => vi.useRealTimers())

test("UI-3: each rollout shows its version, state and ordered hosts by name", async () => {
  stubFetch({ [ROLLOUTS]: { body: { output: { rollouts: [rollout()] } } }, [HOSTS]: { body: { output: { hosts: [makeHost({ id: "h1", name: "web-1" })] } } } })
  renderWithProviders(<RolloutsPage />)
  const card = within(await screen.findByRole("region", { name: "1.2.3 (stable)" }))
  card.getByText("Running")
  const rows = card.getAllByRole("row").slice(1).map((r) => r.textContent)
  expect(rows[0]).toContain("1web-1Committed")
  expect(rows[1]).toContain("2goneUpdating")
  expect(card.getByRole("progressbar", { name: "Update of web-1" }).getAttribute("aria-valuetext")).toBe("Committed")
  expect(card.getByRole("progressbar", { name: "Update of gone" }).getAttribute("aria-valuetext")).toBe("Updating")
  expect(card.getByRole("img", { name: "Hosts updated: 1 of 2 (50%)" })).toBeTruthy()
  expect(screen.getByRole("img", { name: "Outcomes: Succeeded 0, In progress 1, Failed 0, Cancelled 0" })).toBeTruthy()
})

test("a host that waits says for what, a failed one why", async () => {
  const reasons = ["lock compose:shop is held by backup-run:nightly; wait for it to finish", "the health check failed"]
  const hosts = rollout().hosts.map((h, i) => ({ ...h, state: ["updating", "failed"][i]!, error: { code: "x", message: reasons[i]! } }))
  stubFetch({ [ROLLOUTS]: { body: { output: { rollouts: [rollout({ hosts })] } } }, [HOSTS]: { body: { output: { hosts: [] } } } })
  renderWithProviders(<RolloutsPage />)
  const card = within(await screen.findByRole("region", { name: "1.2.3 (stable)" }))
  expect(card.getAllByRole("columnheader")[3]!.textContent).toBe("Reason")
  expect(card.getAllByRole("row").slice(1).map((r) => within(r).getAllByRole("cell")[3]!.textContent)).toEqual(reasons)
})

test("UX-8: an empty list offers to start one", async () => {
  stubFetch({ [ROLLOUTS]: { body: { output: { rollouts: [] } } }, [HOSTS]: { body: { output: { hosts: [] } } } })
  renderWithProviders(<RolloutsPage />)
  await screen.findByText("No rollouts yet")
})

test("a member without a host reads how to get one", async () => {
  stubFetch({ [ROLLOUTS]: noHostYet, [HOSTS]: noHostYet })
  renderWithProviders(<RolloutsPage />, { session: memberSession() })
  await screen.findByText("An admin can give you access to hosts.")
  expect(screen.queryByRole("alert")).toBeNull()
})

test("UX-8: the list re-reads every 5 seconds only while a rollout is running", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let n = 0
  stubFetch({
    [ROLLOUTS]: () => ({ body: { output: { rollouts: [rollout({ state: n++ === 0 ? "running" : "succeeded" })] } } }),
    [HOSTS]: { body: { output: { hosts: [] } } },
  })
  renderWithProviders(<RolloutsPage />)
  await screen.findByText("Running")
  await act(async () => { await vi.advanceTimersByTimeAsync(5000) })
  await screen.findByText("Succeeded", { selector: "[data-status]" })
  await act(async () => { await vi.advanceTimersByTimeAsync(15000) })
  expect(n).toBe(2)
})

test("UX-8: the list keeps re-reading while a rollout is draining", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let n = 0
  stubFetch({
    [ROLLOUTS]: () => ({ body: { output: { rollouts: [rollout({ state: n++ < 2 ? "draining" : "cancelled" })] } } }),
    [HOSTS]: { body: { output: { hosts: [] } } },
  })
  renderWithProviders(<RolloutsPage />)
  await screen.findByText("Draining")
  await act(async () => { await vi.advanceTimersByTimeAsync(5000) })
  await act(async () => { await vi.advanceTimersByTimeAsync(5000) })
  await screen.findByText("Cancelled", { selector: "[data-status]" })
  await act(async () => { await vi.advanceTimersByTimeAsync(15000) })
  expect(n).toBe(3)
})

test("UX-10: cancelling a running rollout sends force and refreshes", async () => {
  const calls = stubFetch({
    [ROLLOUTS]: { body: { output: { rollouts: [rollout()] } } },
    [HOSTS]: { body: { output: { hosts: [] } } },
    [CANCEL_PLAN]: { body: makePlan("core.update.rollout-cancel") },
    [CANCEL_APPLY]: { body: makeChange("core.update.rollout-cancel", rollout({ state: "cancelled" })) },
  })
  renderWithProviders(<RolloutsPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Cancel rollout" }))
  const force = screen.getByRole("checkbox", { name: "Cancel without waiting for the host that is updating" })
  await waitFor(() => expect(document.activeElement).toBe(force))
  await user.click(force)
  await user.click(screen.getByRole("button", { name: "Review change" }))
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Stop rollout" }))
  await within(dialog).findByText("Completed")
  expect(calls.find((c) => c.path.endsWith("cancel/v1/plan"))?.body).toEqual({ input: { rolloutId: "r1", force: true } })
  await waitFor(() => expect(calls.filter((c) => c.path.endsWith("rollouts/v1/read")).length).toBeGreaterThan(1))
})

test("a poll that fails says so and keeps the rollouts and the cancel being asked for", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let down = false
  const busy = { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the controller is busy", code: "unavailable" } }
  stubFetch({ [ROLLOUTS]: () => (down ? busy : { body: { output: { rollouts: [rollout()] } } }), [HOSTS]: { body: { output: { hosts: [] } } } })
  renderWithProviders(<RolloutsPage />)
  const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
  await user.click(await screen.findByRole("button", { name: "Cancel rollout" }))
  await user.click(screen.getByRole("checkbox", { name: "Cancel without waiting for the host that is updating" }))
  down = true
  await act(async () => { await vi.advanceTimersByTimeAsync(5000) })
  expect(await screen.findByText("Couldn't load the rollouts: the controller is busy")).toBeTruthy()
  expect(screen.getByRole("checkbox", { name: "Cancel without waiting for the host that is updating" }).getAttribute("aria-checked")).toBe("true")
  await user.keyboard("{Escape}")
  await user.click(await screen.findByRole("button", { name: "Discard changes" }))
  expect(await screen.findByRole("region", { name: "1.2.3 (stable)" })).toBeTruthy()
  down = false
  await act(async () => { await vi.advanceTimersByTimeAsync(5000) })
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull())
})

test("UX-10: a finished rollout has no cancel button", async () => {
  stubFetch({ [ROLLOUTS]: { body: { output: { rollouts: [rollout({ state: "failed", error: { code: "rollout.host_failed", message: "web-2 failed its health check" } })] } } }, [HOSTS]: { body: { output: { hosts: [] } } } })
  renderWithProviders(<RolloutsPage />)
  await screen.findByText("web-2 failed its health check")
  expect(screen.queryByRole("button", { name: "Cancel rollout" })).toBeNull()
})

test("UX-12: each rollout's host table scrolls inside its own container", async () => {
  stubFetch({ [ROLLOUTS]: { body: { output: { rollouts: [rollout()] } } }, [HOSTS]: { body: { output: { hosts: [] } } } })
  renderWithProviders(<RolloutsPage />)
  const table = await screen.findByRole("table")
  expect(table.closest(".overflow-x-auto")).not.toBeNull()
})

test("UX-10, UX-11: a cancel without force sends force false and keeps its result once the rollout is cancelled", async () => {
  let cancelled = false
  const calls = stubFetch({
    [ROLLOUTS]: () => ({ body: { output: { rollouts: [rollout({ state: cancelled ? "cancelled" : "running" })] } } }),
    [HOSTS]: { body: { output: { hosts: [] } } },
    [CANCEL_PLAN]: { body: makePlan("core.update.rollout-cancel") },
    [CANCEL_APPLY]: () => {
      cancelled = true
      return { body: makeChange("core.update.rollout-cancel", rollout({ state: "cancelled" })) }
    },
  })
  renderWithProviders(<RolloutsPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Cancel rollout" }))
  await user.click(screen.getByRole("button", { name: "Review change" }))
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Stop rollout" }))
  await within(dialog).findByText("Completed")
  expect(calls.find((c) => c.path.endsWith("cancel/v1/plan"))?.body).toEqual({ input: { rolloutId: "r1", force: false } })
  await waitFor(() => expect(screen.queryByRole("button", { name: "Cancel rollout" })).toBeNull())
  within(screen.getByRole("dialog")).getByText("Completed")
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("heading", { name: "1.2.3 (stable)" })))
})

test("UX-10: a failed cancel does not refresh the rollouts", async () => {
  stubFetch({
    [ROLLOUTS]: { body: { output: { rollouts: [rollout()] } } },
    [HOSTS]: { body: { output: { hosts: [] } } },
    [CANCEL_PLAN]: { body: makePlan("core.update.rollout-cancel") },
    [CANCEL_APPLY]: { body: makeChange("core.update.rollout-cancel", null, { state: "failed", error: { code: "change.failed", message: "The controller refused the change." } }) },
  })
  const { client } = renderWithProviders(<RolloutsPage />)
  const invalidate = vi.spyOn(client, "invalidateQueries")
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Cancel rollout" }))
  await user.click(screen.getByRole("button", { name: "Review change" }))
  const dialog = await screen.findByRole("dialog")
  await user.click(await within(dialog).findByRole("button", { name: "Stop rollout" }))
  await within(dialog).findByText("Failed")
  expect(invalidate).not.toHaveBeenCalled()
})
