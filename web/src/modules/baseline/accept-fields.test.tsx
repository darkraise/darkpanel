import { useState } from "react"
import { fireEvent, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"
import { formatDay } from "@/lib/format"
import * as fx from "@/modules/baseline-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import { AcceptFields } from "./accept-fields"
import { asTyped, draftProblems, type AcceptDraft } from "./baseline"

afterEach(() => void vi.unstubAllEnvs())

const NOW = Date.parse(fx.baselineNow)
const findingOf = (id: string) => fx.reportDefault.checks.find((c) => c.id === id)!.findings[0]!

function Form({ check }: { check: string }) {
  const [draft, setDraft] = useState<AcceptDraft>({ reason: "", until: "" })
  const [sent, setSent] = useState(false)
  return (
    <form
      noValidate
      onSubmit={(e) => {
        e.preventDefault()
        setDraft(asTyped(draft, e.currentTarget))
        setSent(true)
      }}
    >
      <AcceptFields finding={findingOf(check)} draft={draft} errors={sent ? draftProblems(draft, NOW) : {}} now={NOW} onChange={setDraft} />
      <button type="submit">Send</button>
    </form>
  )
}

const reason = () => screen.getByLabelText<HTMLTextAreaElement>("Reason")
const until = () => screen.getByLabelText<HTMLInputElement>("Ends on")
const send = () => fireEvent.click(screen.getByRole("button", { name: "Send" }))
// said is what is read out with a field, after whether it is wrong.
const said = (field: HTMLElement) => [field.getAttribute("aria-invalid"), document.getElementById(field.getAttribute("aria-describedby")!)?.textContent]

const NOTE = "Until the end of that day in UTC. Leave empty for no end date."

test("asks for a reason and a last day, and says what ends the acceptance before", async () => {
  const { container } = renderWithProviders(<Form check="ssh.password" />)
  expect([said(reason()), said(until())]).toEqual([["false", "Everybody who may see this host can read it."], ["false", NOTE]])
  expect([reason().rows, reason().maxLength]).toEqual([3, 500])
  expect([until().type, until().min, until().max]).toEqual(["date", "2026-12-23", "2031-12-22"])
  const user = userEvent.setup()
  await user.type(reason(), "Office")
  fireEvent.change(until(), { target: { value: "2027-01-31" } })
  await user.type(reason(), " only")
  expect([reason().value, until().value]).toEqual(["Office only", "2027-01-31"])
  expect([...container.querySelectorAll("form p")].slice(2).map((p) => p.textContent)).toEqual(["It ends earlier when this changes: anna, deploy", "or when it becomes more severe"])
  await expectNoAxeViolations(container)
})

test("a problem stands in place of a field's note", () => {
  renderWithProviders(<Form check="ssh.password" />)
  fireEvent.change(until(), { target: { value: "2026-12-22" } })
  send()
  expect([said(reason()), said(until())]).toEqual([["true", "Say why this is fine here"], ["true", `Choose a day from ${formatDay("2026-12-23")} on`]])
})

// jsdom takes whole days only: it knows no day that is typed in part.
const typeInPart = (partly: boolean) => Object.defineProperty(until(), "validity", { configurable: true, value: { badInput: partly } })

test("a day that is typed only in part is not taken for no day", () => {
  renderWithProviders(<Form check="ssh.password" />)
  const wrong = ["true", "Enter a whole date that exists, or leave it empty"]
  typeInPart(true)
  send()
  expect([until().value, said(until())]).toEqual(["", wrong])

  typeInPart(false)
  fireEvent.change(until(), { target: { value: "2027-01-31" } })
  expect(said(until())).toEqual(["false", NOTE])

  typeInPart(true)
  fireEvent.change(until(), { target: { value: "" } })
  expect(said(until())).toEqual(wrong)

  typeInPart(false)
  send()
  expect(said(until())).toEqual(["false", NOTE])
})

test("names the day on which the finding becomes more severe by itself, in UTC as the day above", () => {
  vi.stubEnv("TZ", "Pacific/Kiritimati")
  renderWithProviders(<Form check="updates.reboot" />)
  const line = () => screen.queryByText(`It becomes high on ${formatDay("2027-01-02")}, which ends it.`)
  expect(line()).not.toBeNull()
  // The plan says so for the same last days.
  const last = (day: string) => (fireEvent.change(until(), { target: { value: day } }), line() !== null)
  expect(["2027-01-01", "2027-01-02", "2027-01-03", ""].map(last)).toEqual([false, true, true, true])
})
