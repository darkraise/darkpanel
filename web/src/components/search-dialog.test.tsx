import { screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { useLeaveQuestion } from "@/lib/leave-question"
import { renderWithProviders } from "@/test/utils"
import { SearchDialog } from "./search-dialog"

function Page({ ask }: { ask: () => void }) {
  useLeaveQuestion(true, ask)
  return <SearchDialog open onOpenChange={() => undefined} places={[{ label: "Monitors", open: "/monitors" }]} />
}

test("a page that would lose something is asked before the search leaves it", async () => {
  const ask = vi.fn()
  renderWithProviders(<Page ask={ask} />, { path: "/here" })
  await userEvent.setup().click(await screen.findByRole("option", { name: "Monitors" }))
  expect(ask).toHaveBeenCalledOnce()
  expect(screen.getByTestId("location").textContent).toBe("/here")
})
