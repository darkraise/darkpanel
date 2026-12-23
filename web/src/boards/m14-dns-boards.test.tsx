import { cleanup, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, test, vi } from "vitest"
import type { ChangeError, Plan } from "@/api/types"
import { ChangeDialog, type ChangeDialogProps } from "@/components/change-dialog"
import { FormDialog } from "@/components/form-dialog"
import { Refusal } from "@/components/refusal"
import { WRITING } from "@/modules/cloudflare/dns/dns"
import * as fx from "@/modules/cloudflare/dns/fixtures"
import { HostAddress } from "@/modules/cloudflare/dns/host-address"
import { NEW_RECORD } from "@/modules/cloudflare/dns/record-draft"
import { RecordFields } from "@/modules/cloudflare/dns/record-fields"
import { ReviewFailure } from "@/modules/cloudflare/dns/refusal"
import { ServedBy } from "@/modules/cloudflare/dns/served-by"
import { makeChange, renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { App } from "@/app"

const STATES: Record<string, string[]> = {
  domains: ["Domains: in every state", "Domains: loading", "Domains: the read failed", "Domains: a later read failed", "Domains: no account", "Domains: none", "Domains: the worst case"],
  zone: [
    "Domain: records with every kind of lock",
    "Domain: loading",
    "Domain: the read failed",
    "Domain: a later read failed",
    "Domain: no records",
    "Domain: a filter",
    "Domain: no record matches",
    "Domain: waiting for name servers",
    "Domain: not set up",
    "Domain: moved away",
    "Domain: another state",
    "Domain: answered by another provider",
    "Domain: a copy",
    "Domain: for private networks",
    "Domain: paused",
    "Domain: over 5,000 records",
    "Domain: the names in use are not known",
    "Domain: no limit is known",
    "Domain: facts that could not be read",
    "Domain: all records locked",
    "Domain: the worst case",
    "Domain: menus and tips",
  ],
  form: [
    "Form: A",
    "Form: AAAA",
    "Form: CNAME",
    "Form: MX",
    "Form: TXT",
    "Form: SRV",
    "Form: CAA",
    "Form: CAA, reports",
    "Form: NS",
    "Form: field errors",
    "Form: a record that is changed",
    "Form: characters that are not seen",
    "Form: a record in use",
    "Form: a value that cannot be proxied",
    "Form: a paused domain",
    "Form: the address of a host",
    "Form: a host without an address",
    "Form: nothing changed",
    "Form: the change is planned",
    "Form: refused",
    "Form: the longest refusal",
  ],
  details: [
    "Details: a text of 4,000 characters",
    "Details: SRV",
    "Details: CAA",
    "Details: LOC",
    "Details: NAPTR",
    "Details: TLSA",
    "Details: a locked record",
    "Details: a record made here",
    "Details: characters that are not seen",
  ],
  review: [
    "Review: add",
    "Review: change",
    "Review: a guard failed",
    "Review: the guard is overridden",
    "Review: delete a name that hosts serve",
    "Review: planning",
    "Review: refused",
    "Review: writing",
    "Review: done",
    "Review: a lost answer",
    "Review: stored differently",
    "Review: the worst case",
    "Review: words that pass by",
  ],
  changes: ["Changes: ten", "Changes: a later read failed", "Changes: none"],
}

async function open(board: string) {
  stubFetch({ "GET /api/v1/auth/session": { status: 401, body: { type: "about:blank", title: "Authentication required", status: 401, detail: "log in first", code: "auth.required" } } })
  renderWithProviders(<App />, { path: `/__boards/m14-dns?board=${board}` })
  // The boards chunk loads lazily, which takes seconds on a slow CI runner.
  const states = await screen.findAllByRole("region", { name: /^(Domains|Domain|Form|Details|Review|Changes): / }, { timeout: 10_000 })
  return Object.fromEntries(states.map((s) => [within(s).getAllByRole("heading", { level: 2 })[0]!.textContent, s]))
}

// drawn is the frame of a dialog on a board.
const drawn = (state: HTMLElement) => within(state).getAllByRole("group")[0]!

// textOf is what a dialog says. The words of the kit's close button and of the live
// region stand on no board.
function textOf(dialog: HTMLElement): string {
  const copy = dialog.cloneNode(true) as HTMLElement
  for (const el of copy.querySelectorAll("[aria-label='Change progress'], button:has(> .sr-only)")) el.remove()
  return copy.textContent
}

// looks is how a dialog looks where that says something: the state of its steps, its
// badges, its alerts and its buttons.
const looks = (dialog: HTMLElement) => ({
  text: textOf(dialog),
  steps: [...dialog.querySelectorAll("ol [data-status]")].map((s) => s.getAttribute("data-status")),
  alerts: [...dialog.querySelectorAll("[role=alert]")].map((a) => [a.getAttribute("data-variant"), a.textContent]),
  badges: [...dialog.querySelectorAll(".dr-badge")].map((b) => [b.textContent, b.getAttribute("data-variant")]),
  buttons: within(dialog).getAllByRole("button").flatMap((b) => (["Apply", "Close"].includes(b.textContent) && !b.querySelector(".sr-only") ? [[b.textContent, (b as HTMLButtonElement).disabled, b.getAttribute("data-variant")]] : [])),
  links: within(dialog).queryAllByRole("link").map((l) => l.textContent),
  ticks: within(dialog).queryAllByRole("checkbox").map((c) => c.getAttribute("aria-checked")),
})

afterEach(() => vi.unstubAllGlobals())

describe("the boards of the DNS pages", () => {
  test.each(Object.entries(STATES))("%s shows every state", async (board, states) => {
    expect(Object.keys(await open(board))).toEqual(states)
  }, 20_000)

  test("a form is drawn as the dialog shows it", async () => {
    const boards = await open("form")
    const [refused, planned] = ["Form: refused", "Form: the change is planned"].map((s) => textOf(drawn(boards[s]!)))
    cleanup()
    const shown = (draft: object, rest: { refused?: string; busy?: boolean }) => {
      const typed = { ...NEW_RECORD, ...draft }
      const { unmount } = renderWithProviders(
        <FormDialog
          title="Add record"
          description="Nothing is written before you have reviewed the change."
          hidden={false}
          busy={rest.busy}
          refused={rest.refused && <Refusal text={rest.refused} />}
          onCancel={vi.fn()}
          onSubmit={vi.fn()}
        >
          <RecordFields id="f" zone={fx.domains.default.list.zone} draft={typed} errors={{}} onChange={vi.fn()} below={<HostAddress hosts={fx.hosts} value={typed.content} onAsk={vi.fn()} onAddress={vi.fn()} />} />
        </FormDialog>,
      )
      const text = textOf(screen.getByRole("dialog"))
      unmount()
      return text
    }
    expect(refused).toBe(shown({ name: "derp", content: "203.0.113.31", proxied: true }, { refused: fx.refused.proxiedInUse.message }))
    expect(planned).toBe(shown({ name: "status", content: "203.0.113.7" }, { busy: true }))
  }, 20_000)

  test("a review is drawn as the change dialog shows it", async () => {
    const boards = await open("review")
    const drawings = Object.fromEntries(Object.entries(boards).slice(0, -1).map(([state, el]) => [state, looks(drawn(el))]))
    cleanup()

    const path = (action: string, op: string) => `POST /api/v1/actions/${action}/v1/${op}`
    const [create, update, remove] = ["create", "update", "delete"].map((a) => `cloudflare.record.${a}`) as [string, string, string]
    const refusedBy = ({ code, message }: fx.Refusal): StubHandler => ({ status: 409, body: { type: "about:blank", title: "Conflict", status: 409, detail: message, code } })
    const ending = (action: string, state: string, error: ChangeError | null = null): Record<string, StubHandler> => {
      const change = makeChange(action, null, { class: "compensable", state, error })
      return { [path(action, "apply")]: { body: change }, "GET /api/v1/changes/c1": { body: change } }
    }
    const shown = async (title: string, name: string, { answers = {}, press = [], ...props }: Partial<ChangeDialogProps> & { answers?: Record<string, StubHandler>; press?: string[] } = {}) => {
      stubFetch(answers)
      const { unmount } = renderWithProviders(
        <ChangeDialog open onOpenChange={vi.fn()} title={title} target={{ name, version: 1 }} input={{}} doing={WRITING} refusal={(failure) => <ReviewFailure failure={failure} />} {...props} />,
      )
      const dialog = screen.getByRole("dialog")
      for (const name of press) await userEvent.click(within(dialog).getByRole(name === "Apply" ? "button" : "checkbox", { name }))
      if (press.length > 0) await waitFor(() => expect(within(dialog).queryByRole("button", { busy: true })).toBeNull())
      if (props.plan === undefined && answers[path(name, "plan")] !== undefined) await within(dialog).findByRole("alert")
      const view = looks(dialog)
      unmount()
      return view
    }
    const served = (name: string) => <ServedBy name={name} serving={["vps-1", "web-1"]} unasked={["db-1"]} />
    const reviewed = (title: string, plan: Plan, more: Parameters<typeof shown>[2] = {}) => shown(title, plan.action, { plan, ...more })

    expect(drawings).toEqual({
      "Review: add": await reviewed("Add A record status.example.com", fx.plans.create),
      "Review: change": await reviewed("Change ssh.example.com", fx.plans.change),
      "Review: a guard failed": await reviewed("Change blog.example.com", fx.plans.guard),
      "Review: the guard is overridden": await reviewed("Change blog.example.com", fx.plans.guard, { answers: { [path(update, "plan")]: { body: fx.plans.overridden } }, press: ["Override cloudflare.origin"] }),
      "Review: delete a name that hosts serve": await reviewed("Delete A record blog.example.com", fx.plans.delete, { note: served("blog.example.com") }),
      "Review: planning": await shown("Delete A record blog.example.com", remove),
      "Review: refused": await shown("Delete A record panel.example.com", remove, { answers: { [path(remove, "plan")]: refusedBy(fx.refused.inUse) } }),
      "Review: writing": await reviewed("Add A record status.example.com", fx.plans.create, { answers: ending(create, "applying"), press: ["Apply"] }),
      "Review: done": await reviewed("Add A record status.example.com", fx.plans.create, { answers: ending(create, "completed"), press: ["Apply"] }),
      "Review: a lost answer": await reviewed("Add A record vpn.example.com", fx.plans.create, { answers: ending(create, fx.ended.lost.state, fx.ended.lost.error), press: ["Apply"] }),
      "Review: stored differently": await reviewed("Change ssh.example.com", fx.plans.change, { answers: ending(update, fx.ended.differs.state, fx.ended.differs.error), press: ["Apply"] }),
      "Review: the worst case": await reviewed("Change example.com", fx.crowdedPlan, { note: served("example.com") }),
    })
  }, 60_000)
})
