import { useState, type ReactNode } from "react"
import { act, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import { useReviews } from "@/lib/reviews"
import { expectNoAxeViolations } from "@/test/a11y"
import { makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { ReviewDialog } from "./review-dialog"

const DELETE = "cloudflare.record.delete"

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
