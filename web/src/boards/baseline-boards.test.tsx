import { cleanup, screen, within } from "@testing-library/react"
import { describe, expect, test, vi } from "vitest"
import type { Plan } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import * as fx from "@/modules/baseline-fixtures"
import { renderWithProviders, stubFetch } from "@/test/utils"
import { App } from "@/app"

const signedOut = {
  status: 401,
  body: { type: "about:blank", title: "Authentication required", status: 401, detail: "log in first", code: "auth.required" },
}

const STATES: Record<string, string[]> = {
  report: [
    "Tab: findings of every severity",
    "Tab: nothing open",
    "Tab: nothing open, twelve checks unknown",
    "Tab: nothing open, a check made only in part",
    "Tab: findings the last check could not confirm",
    "Tab: 62 findings of one kind",
    "Tab: never checked",
    "Tab: the first check failed",
    "Tab: a check waits",
    "Tab: a check runs",
    "Tab: the last check failed",
    "Tab: a check runs after a failed one",
    "Tab: the host is offline",
    "Tab: an old report",
    "Tab: an old report with nothing open",
    "Tab: an old report, nothing open, checks unknown",
    "Tab: accepted findings",
    "Tab: unknown checks",
    "Tab: passed checks",
    "Tab: checks that do not apply",
    "Tab: a list without anything",
    "Tab: the worst case",
    "Tab: a viewer",
    "Tab: loading",
    "Tab: the read failed",
    "Tab: a later read failed",
    "Tab: turned off on this host",
    "Tab: an agent that is too old",
    "Tab: a revoked host",
    "Tab: words that open or pass by",
  ],
  finding: [
    "Sheet: a page repairs it",
    "Sheet: a command repairs it",
    "Sheet: a page and a command",
    "Sheet: a name without a command",
    "Sheet: an operator, who may repair it",
    "Sheet: an operator, a repair for admins",
    "Sheet: a viewer",
    "Sheet: the program of a unit, a viewer",
    "Sheet: the program of a unit, an admin",
    "Sheet: not confirmed",
    "Sheet: there may be more",
    "Sheet: accepted until a day",
    "Sheet: accepted without an end date",
    "Sheet: open again, the value changed",
    "Sheet: open again, more severe",
    "Sheet: open again, the last day passed",
    "Sheet: open again, withdrawn",
    "Sheet: a check that passed",
    "Sheet: an unknown check",
    "Sheet: a check that does not apply",
    "Sheet: the worst case",
  ],
  accept: [
    "Accept: empty",
    "Accept: field errors",
    "Accept: a day typed only in part",
    "Accept: a finding that will rise",
    "Accept: the finding changed meanwhile",
    "Accept: review",
    "Accept: change an acceptance",
    "Accept: review of a change",
    "Accept: withdraw",
    "Accept: the worst case",
  ],
  fleet: [
    "Page: default",
    "Page: one host",
    "Page: no hosts",
    "Page: hosts without a report",
    "Page: old reports",
    "Page: a filter",
    "Page: no host matches",
    "Page: 200 hosts",
    "Page: loading",
    "Page: the read failed",
    "Page: a later read failed",
  ],
}

async function open(board: string) {
  stubFetch({ "GET /api/v1/auth/session": signedOut })
  renderWithProviders(<App />, { path: `/__boards/baseline?board=${board}` })
  // The boards chunk loads lazily, which takes seconds on a slow CI runner.
  const states = await screen.findAllByRole("region", { name: /^(Tab|Sheet|Accept|Page): / }, { timeout: 10_000 })
  return Object.fromEntries(states.map((s) => [within(s).getAllByRole("heading", { level: 2 })[0]!.textContent, within(s)]))
}

describe("the security check's boards", () => {
  test.each(Object.entries(STATES))("%s shows every state", async (board, states) => {
    expect(Object.keys(await open(board))).toEqual(states)
  }, 20_000)

  test("a sheet has decisions for admins only, and a viewer no way to act", async () => {
    const sheets = await open("finding")
    expect(sheets["Sheet: a page repairs it"]!.getByRole("button", { name: "Accept…" })).toBeTruthy()
    expect(sheets["Sheet: an operator, who may repair it"]!.queryByRole("button")).toBeNull()
    expect(["link", "button"].map((role) => sheets["Sheet: a viewer"]!.queryByRole(role))).toEqual([null, null])
  }, 20_000)

  test("a review is drawn as the change dialog shows it", async () => {
    const boards = await open("accept")
    const drawn = Object.fromEntries(["review", "review of a change", "withdraw"].map((state) => [state, boards[`Accept: ${state}`]!.getByRole("group").textContent]))
    cleanup()
    const shown = (title: string, plan: Plan) => {
      const { unmount } = renderWithProviders(<ChangeDialog open onOpenChange={vi.fn()} title={title} target={{ name: plan.action, version: plan.version }} plan={plan} />)
      const dialog = screen.getByRole("dialog")
      within(dialog).getByRole("button", { name: "Close" }).remove()
      const text = dialog.textContent
      unmount()
      return text
    }
    expect(drawn).toEqual({
      review: shown("Accept this finding", fx.acceptPlan),
      "review of a change": shown("Accept this finding", fx.changePlan),
      withdraw: shown("Withdraw the acceptance", fx.withdrawPlan),
    })
  }, 20_000)
})
