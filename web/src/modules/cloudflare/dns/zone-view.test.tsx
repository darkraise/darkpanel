import { screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import * as fx from "./fixtures"
import { AllDomains, ZoneFacts, ZoneHeader, ZoneNotices, type ZoneHeaderProps } from "./zone-view"

function show({ details, list }: fx.Domain, over: Partial<ZoneHeaderProps> = {}) {
  const picked = { onAdd: vi.fn(), onRefresh: vi.fn(), onChanges: vi.fn(), onCopy: vi.fn() }
  const page = renderWithProviders(
    <>
      <AllDomains />
      <ZoneHeader zone={list.zone} at={list.readAt} busy={false} {...picked} {...over} />
      <ZoneNotices zone={list.zone} details={details} total={list.total} />
      <ZoneFacts details={details} total={list.total} />
    </>,
  )
  return { ...page, ...picked }
}

const buttons = () => screen.getAllByRole("button").map((b) => b.textContent)
const facts = () => [...screen.getByRole("group", { name: "About the domain" }).children].map((f) => (f.querySelector("[aria-label]") ?? f).getAttribute("aria-label"))
const notices = () => screen.queryAllByRole("note").map((n) => [n.dataset.variant, ...[...n.querySelectorAll("p")].map((p) => p.textContent)])

test("a domain has its state, its facts and what can be done with it", async () => {
  const { container, ...picked } = show(fx.domains.default)
  const user = userEvent.setup()
  expect(screen.getByRole("link", { name: "All domains" }).getAttribute("href")).toBe("/cloudflare/dns")
  expect(screen.getByRole("heading", { level: 2 }).textContent).toBe("example.com")
  expect(screen.getByText("Active").closest<HTMLElement>("[data-status]")!.dataset.status).toBe("ok")
  expect(buttons()).toEqual(["Add record", "Refresh", "Recent changes", "Download a copy"])
  expect(facts()).toEqual(["Records: 35 of 200 (18%)", "DNSSEC: On", "Name servers: ada.ns.cloudflare.com, bob.ns.cloudflare.com"])
  expect(notices()).toEqual([])
  for (const button of screen.getAllByRole("button")) await user.click(button)
  for (const f of [picked.onAdd, picked.onRefresh, picked.onChanges, picked.onCopy]) expect(f).toHaveBeenCalledOnce()
  await expectNoAxeViolations(container)
})

test.each<[name: keyof typeof fx.domains, variant: string]>([
  ["pending", "warning"],
  ["initializing", "warning"],
  ["moved", "destructive"],
  ["inactive", "info"],
  ["partial", "info"],
  ["secondary", "info"],
  ["internal", "info"],
  ["large", "info"],
  ["names", "warning"],
])("the domain %s says why nothing can be added", async (name, variant) => {
  const { container } = show(fx.domains[name])
  expect(notices().map(([v]) => v)).toEqual([variant])
  expect(buttons()).toEqual(["Refresh", "Recent changes", "Download a copy"])
  await expectNoAxeViolations(container)
})

test("a paused domain says what that means, and records can be added", () => {
  show(fx.domains.paused)
  expect(notices()).toEqual([["warning", "Paused at Cloudflare: all records answer as DNS only, so server addresses are public."]])
  expect(buttons()).toContain("Add record")
})

test("what is not known of a domain is not made up", () => {
  const { unmount } = show(fx.domains.noQuota)
  expect(facts()[0]).toBe("Records: 35")
  unmount()
  const { unmount: next } = show(fx.domains.large)
  expect(facts()[0]).toBe("Records: 12,400")
  next()
  const { unmount: last } = show(fx.domains.unread)
  expect(facts()).toEqual(["Records: 35", "DNSSEC: Unknown", "Name servers: ada.ns.cloudflare.com, bob.ns.cloudflare.com"])
  last()
  const { list, details } = fx.domains.default
  renderWithProviders(
    <>
      <ZoneHeader zone={list.zone} at={list.readAt} busy={false} onRefresh={vi.fn()} onAdd={vi.fn()} onCopy={vi.fn()} />
      <ZoneFacts details={undefined} total={list.total} />
    </>,
  )
  expect(facts()).toEqual(["Records: 35", "DNSSEC: Unknown", "Name servers: Unknown"])
  // The changes come with what could not be read.
  expect(details.changes).toHaveLength(10)
  expect(buttons()).toEqual(["Add record", "Refresh", "Download a copy"])
})

test("a domain without name servers of Cloudflare says so", () => {
  show(fx.domains.partial)
  expect(facts()[2]).toBe("Name servers: None")
})

test("the copy is not asked for twice at once", async () => {
  const { onCopy } = show(fx.domains.default, { copying: true })
  await userEvent.click(screen.getByRole("button", { name: "Download a copy", busy: true }))
  expect(onCopy).not.toHaveBeenCalled()
})
