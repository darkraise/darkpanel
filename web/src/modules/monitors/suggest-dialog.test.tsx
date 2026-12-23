import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import * as fx from "./fixtures"
import { SuggestDialog } from "./suggest-dialog"
import type { MonitorList, SuggestionList } from "./types"

const action = (name: string, op = "read") => `POST /api/v1/actions/${name}/v1/${op}`
const ok = (output: unknown): StubResponse => ({ body: { output } })
const ADD = action("monitors.suggestion.add", "plan")
const TEST = action("monitors.monitor.test")

function show(known: SuggestionList, { list = fx.lists.default, routes = {} }: { list?: MonitorList; routes?: Record<string, StubHandler> } = {}) {
  const calls = stubFetch({ [action("core.host.list")]: ok({ hosts: fx.formHosts }), [action("monitors.suggestion.list")]: ok(known), ...routes })
  const onReview = vi.fn()
  renderWithProviders(<SuggestDialog list={list} hidden={false} onCancel={() => undefined} onReview={onReview} onAdd={() => undefined} />)
  const inputs = (route: string) => calls.filter((c) => `${c.method} ${c.path}` === route).map((c) => (c.body as { input: unknown }).input)
  return { inputs, onReview, user: userEvent.setup() }
}

const tick = (name: string) => screen.findByRole("checkbox", { name })
const results = () => within(screen.getByRole("table", { name: "Suggestions" })).getAllByRole("row").slice(1).map((r) => (r as HTMLTableRowElement).cells[4]!.textContent)
const ticked = () => screen.getAllByRole("checkbox").filter((c) => c.getAttribute("aria-checked") === "true")

test("tests and adds the ticked names only", async () => {
  const { user, inputs, onReview } = show(fx.suggestions.notes, {
    routes: {
      [ADD]: { body: makePlan("monitors.suggestion.add") },
      [TEST]: ({ body }) => ok(fx.testsOf((body as { input: { checks: { id: string }[] } }).input.checks.map((c) => c.id))),
    },
  })
  await tick("git.example.com")
  expect(ticked()).toEqual([])
  expect(within(screen.getByRole("list", { name: "Left out" })).getAllByRole("listitem").map((n) => n.textContent)).toEqual([
    "3 names are monitored already.", "2 proxy hosts are turned off.", "web-3 did not answer, so its names are missing.",
    "Nginx Proxy Manager on web-1 knows more names than fit here. They follow once some of these are monitored.",
  ])
  // Behind an access list the proxy answers a check itself.
  const warned = within(screen.getByRole("table", { name: "Suggestions" })).getAllByRole("row").filter((r) => /tells whether the proxy answers, not whether the site does/.test(r.textContent))
  expect(warned.map((r) => within(r).getByRole("checkbox"))).toEqual([await tick("admin.example.com")])
  await user.click(screen.getByRole("button", { name: "Add monitors" }))
  expect((await screen.findByRole("alert")).textContent).toBe("Tick the names you want first.")

  ;(await tick("admin.example.com")).focus()
  await user.keyboard(" ")
  await user.click(await tick("git.example.com"))
  await user.click(screen.getByRole("button", { name: "Test selected" }))
  await waitFor(() => expect(results()).toEqual(["—", "200 in 80 ms", "The server answered 404", "—", "—"]))
  expect(within(screen.getByRole("dialog")).getByRole("status").textContent).toBe("1 of 2 passed.")
  const admin = { target: "https://admin.example.com/", expectStatus: "200-299,401,403" }
  const git = { target: "https://git.example.com/" }
  const check = { kind: "http", timeoutSeconds: 10 }
  expect(inputs(TEST)).toEqual([{ placeId: "h-control-1", checks: [{ id: "admin.example.com", ...check, ...admin }, { id: "git.example.com", ...check, ...git }] }])

  await user.click(screen.getByRole("button", { name: "Add 2 monitors" }))
  await waitFor(() => expect(onReview).toHaveBeenCalledOnce())
  const input = { placeId: "h-control-1", monitors: [{ name: "admin.example.com", hostId: "h-web-1", ...admin }, { name: "git.example.com", ...git }] }
  expect(inputs(ADD)).toEqual([input])
  expect(onReview.mock.calls[0]![0]).toMatchObject({ title: "Add 2 monitors", input, done: "2 monitors added" })
})

test.each([
  ["at 100", fx.lists.default, 100, "100 at a time"],
  ["at the room of the place", fx.lists.crowded, 12, "control-1 has room for 12 more"],
])("Select all stops %s", async (_, list, most, why) => {
  const { user } = show(fx.suggestions.worst, { list })
  await user.click(await screen.findByRole("button", { name: "Select all" }))
  expect(ticked()).toHaveLength(most)
  expect(screen.getByText(why)).toBeTruthy()
  expect(screen.getByRole("button", { name: `Add ${most} monitors` })).toBeTruthy()
  expect(screen.getAllByRole("checkbox").filter((c) => (c as HTMLButtonElement).disabled)).toHaveLength(300 - most)
}, 20_000)

test("a name that was taken meanwhile says so at its row", async () => {
  const { user } = show(fx.suggestions.default, {
    routes: {
      [ADD]: { status: 422, body: { type: "about:blank", title: "Refused", status: 422, detail: "the input is invalid", code: "request.invalid_input", errors: [{ path: "/monitors/1/name", message: "another monitor has this name" }] } },
    },
  })
  await user.click(await tick("git.example.com"))
  await user.click(await tick("photos.example.com"))
  await user.click(screen.getByRole("button", { name: "Add 2 monitors" }))
  const photos = await tick("photos.example.com")
  await waitFor(() => expect(document.activeElement).toBe(photos))
  expect(document.getElementById(photos.getAttribute("aria-describedby")!)!.textContent).toBe("another monitor has this name")
  expect(ticked()).toHaveLength(2)
})
