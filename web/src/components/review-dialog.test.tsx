import { useState, type ReactNode } from "react"
import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { afterEach, expect, test } from "vitest"
import { changeQueryKey } from "@/api/client"
import { useReviews } from "@/lib/reviews"
import { expectNoAxeViolations } from "@/test/a11y"
import { makeChange, makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { ReviewDialog } from "./review-dialog"

const DELETE = "cloudflare.record.delete"

afterEach(() => act(() => void toast.dismiss()))

test.each<[string, string | undefined, string]>([
  ["under the review's own note", "Mail to example.com can be refused.", "Mail to example.com can be refused.Nginx Proxy Manager on vps-1 serves this name."],
  ["alone where the review has none", undefined, "Nginx Proxy Manager on vps-1 serves this name."],
])("what a page learns while the dialog is open stands %s", async (_, own, want) => {
  stubFetch({ [`POST /api/v1/actions/${DELETE}/v1/plan`]: { body: makePlan(DELETE) } })
  let learn: (note: ReactNode) => void = () => {}
  function Page() {
    const reviews = useReviews({ queryKey: ["cloudflare"], onLeave: () => {} })
    const [note, setNote] = useState<ReactNode>(null)
    learn = setNote
    return (
      <>
        <button onClick={() => reviews.open({ action: DELETE, title: "Delete A record www.example.com", input: {}, done: "Record deleted", note: own })}>Delete</button>
        <ReviewDialog reviews={reviews} note={note} />
      </>
    )
  }
  renderWithProviders(<Page />)
  await userEvent.setup().click(screen.getByRole("button", { name: "Delete" }))
  const dialog = await screen.findByRole("dialog")
  await screen.findByLabelText("Planned changes")
  expect(screen.queryByRole("alert")?.textContent).toBe(own)
  act(() => learn(<p>Nginx Proxy Manager on vps-1 serves this name.</p>))
  expect(screen.getByRole("alert").textContent).toBe(want)
  await expectNoAxeViolations(dialog)
})

test.each([null, false, "", [[]]])("a page that has learned nothing draws no box: %j", async (note) => {
  stubFetch({ [`POST /api/v1/actions/${DELETE}/v1/plan`]: { body: makePlan(DELETE) } })
  function Page({ own }: { own: ReactNode }) {
    const reviews = useReviews({ queryKey: ["cloudflare"], onLeave: () => {} })
    return (
      <>
        <button onClick={() => reviews.open({ action: DELETE, title: "Delete A record www.example.com", input: {}, done: "Record deleted", note: own })}>Delete</button>
        <ReviewDialog reviews={reviews} note={note} />
      </>
    )
  }
  const user = userEvent.setup()
  for (const own of [undefined, note]) {
    const { unmount } = renderWithProviders(<Page own={own} />)
    await user.click(screen.getByRole("button", { name: "Delete" }))
    await screen.findByLabelText("Planned changes")
    expect(screen.queryByRole("alert")).toBeNull()
    unmount()
  }
})

test.each<[string, cause: string | undefined, said: string, rest?: string]>([
  ["in the words of the page", "cloud.uncertain_outcome", "Nobody knows whether it is stored."],
  ["in its own where the page has none", undefined, "unresolved effects: 1 cloudflare.record:?e0cca/A/www.example.com (uncertain)"],
  ["with no more than the first line of its own", undefined, "the images were put back", "\nThe end of the log:\nline one"],
])("a change that fails once its dialog is closed says so %s, and leads to its page", async (_, cause, said, rest = "") => {
  const running = makeChange(DELETE, null, { id: "c-lost", state: "applying" })
  let change = running
  stubFetch({
    [`POST /api/v1/actions/${DELETE}/v1/plan`]: { body: makePlan(DELETE) },
    [`POST /api/v1/actions/${DELETE}/v1/apply`]: { status: 202, body: running },
    "GET /api/v1/changes/c-lost": () => ({ body: change }),
  })
  function Page() {
    const reviews = useReviews({
      queryKey: ["cloudflare"],
      onLeave: () => {},
      explain: (failure) => (failure.cause === "cloud.uncertain_outcome" ? "Nobody knows whether it is stored." : undefined),
    })
    return (
      <>
        <button onClick={() => reviews.open({ action: DELETE, title: "Delete A record www.example.com", input: {}, done: "Record deleted" })}>Delete</button>
        <ReviewDialog reviews={reviews} />
        <Toaster />
      </>
    )
  }
  const { client } = renderWithProviders(<Page />)
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Delete" }))
  await waitFor(() => expect(within(screen.getByRole("dialog")).getByRole<HTMLButtonElement>("button", { name: "Delete" }).disabled).toBe(false))
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" }))
  await screen.findByText("Applying")
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  change = { ...running, state: "needs_repair", error: { code: "core.needs_repair", message: (cause === undefined ? said : "unresolved effects: 1") + rest, cause } }
  await act(() => client.invalidateQueries({ queryKey: changeQueryKey("c-lost") }))
  const told = await waitFor(() => {
    const toast = [...document.querySelectorAll(".dr-toast")].find((t) => t.querySelector(".dr-toast-title")!.textContent === "Failed: Delete A record www.example.com")
    expect(toast).toBeDefined()
    return toast!
  })
  expect(told.querySelector(".dr-toast-description")!.textContent).toBe(said)
  // Nothing else says it any more, so it does not go by itself.
  expect(told.querySelector(".dr-toast-progress")).toBeNull()
  await user.click(screen.getByRole("button", { name: "View change" }))
  expect(screen.getByTestId("location").textContent).toBe("/changes/c-lost")
})
