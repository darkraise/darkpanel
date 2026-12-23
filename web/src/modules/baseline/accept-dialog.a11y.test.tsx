import { screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, test, vi } from "vitest"
import * as fx from "@/modules/baseline-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders, stubFetch } from "@/test/utils"
import { AcceptDialog } from "./accept-dialog"

const PLAN = "POST /api/v1/actions/baseline.finding.accept/v1/plan"
const send = async (reason: string) => {
  const user = userEvent.setup()
  if (reason !== "") await user.type(screen.getByLabelText("Reason"), reason)
  await user.click(screen.getByRole("button", { name: "Review change" }))
}

const states: [string, check: string, reach: () => Promise<unknown>][] = [
  ["empty", "ssh.password", async () => {}],
  ["one that will rise", "updates.reboot", () => screen.findByText(/^It becomes high on/)],
  ["the change of an acceptance", "docker.socket-mount", async () => {}],
  ["a field with an error", "ssh.password", async () => {
    await send("")
    await screen.findByText("Say why this is fine here")
  }],
  ["refused", "ssh.password", async () => {
    await send("Office only")
    await screen.findByRole("alert")
  }],
]

afterEach(() => document.documentElement.classList.remove("dark"))

describe.each(["light", "dark"])("the form in %s", (theme) => {
  test.each(states)("has no axe violation: %s", async (_, check, reach) => {
    document.documentElement.classList.toggle("dark", theme === "dark")
    stubFetch({ [PLAN]: { status: 409, body: { status: 409, code: "baseline.finding_changed", detail: "The finding has changed since you opened it." } } })
    const nothing = vi.fn()
    const finding = fx.reportDefault.checks.find((c) => c.id === check)!.findings[0]!
    renderWithProviders(<AcceptDialog hostId="h1" check={check} finding={finding} hidden={false} onChanged={nothing} onCancel={nothing} onReview={nothing} />)
    await reach()
    await expectNoAxeViolations(screen.getByRole("dialog"))
  })
})
