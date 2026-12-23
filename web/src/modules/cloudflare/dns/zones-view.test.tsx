import { screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { formatTime } from "@/lib/format"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import * as fx from "./fixtures"
import { NotConnected, ZonesHeader, ZonesView } from "./zones-view"

test("the domains stand with their state and who answers for them, and lead to their records", async () => {
  const { container } = renderWithProviders(
    <>
      <ZonesHeader />
      <ZonesView zones={fx.zonesDefault.zones} />
    </>,
  )
  const [head, ...rows] = screen.getByRole<HTMLTableElement>("table", { name: "Domains" }).rows
  const columns = [...head!.cells].map((c) => c.textContent)
  expect(columns).toEqual(["Domain", "State", "Answered by"])
  expect(rows.map((r) => [...r.cells].map((c) => c.textContent))).toEqual([
    ["example.com", "Active", "Cloudflare"],
    ["example.net", "Paused at Cloudflare", "Cloudflare"],
    ["example.org", "Waiting for name servers", "Cloudflare"],
    ["legacy-shop.com", "Moved away", "Cloudflare"],
    ["mirror.example.net", "Active", "A copy of another server"],
    ["parked.example.org", "Read only", "Cloudflare"],
    ["partner.example.org", "Active", "Another provider"],
    ["xn--bcher-kva.example.net", "Not set up", "Cloudflare"],
  ])
  expect(rows.map((r) => r.querySelector<HTMLElement>("[data-status]")!.dataset.status)).toEqual(["ok", "info", "warn", "error", "ok", "off", "ok", "warn"])
  // Where the table stands as cards, this label is all that names a value.
  for (const r of rows) expect([...r.cells].map((c) => c.dataset.label)).toEqual(columns)
  expect(within(rows[0]!).getByRole("link").getAttribute("href")).toBe(`/cloudflare/dns/${fx.zonesDefault.zones[0]!.id}`)
  expect(screen.getByText("Only domains the token may read are listed.")).toBeTruthy()
  await expectNoAxeViolations(container)
})

test("the header says when the domains were read and reads them again, but not twice at once", async () => {
  const onRefresh = vi.fn()
  const header = (busy: boolean) => <ZonesHeader read={{ at: fx.dnsNow, busy, onRefresh }} />
  const { rerender } = renderWithProviders(header(false))
  const user = userEvent.setup()
  expect(screen.getByText(`Read ${formatTime(fx.dnsNow)}`).role).toBe("status")
  await user.click(screen.getByRole("button", { name: "Refresh" }))
  expect(onRefresh).toHaveBeenCalledOnce()
  rerender(header(true))
  await user.click(screen.getByRole("button", { name: "Refresh", busy: true }))
  expect(onRefresh).toHaveBeenCalledOnce()
})

test("without domains or an account the page says what to do next", async () => {
  const { container, unmount } = renderWithProviders(
    <>
      <ZonesHeader />
      <ZonesView zones={[]} />
    </>,
  )
  expect(screen.getByRole("heading", { level: 3 }).textContent).toBe("The token sees no domains")
  expect(screen.getByText("Add one at Cloudflare, or give the token Zone Read for it.")).toBeTruthy()
  await expectNoAxeViolations(container)
  unmount()
  renderWithProviders(<NotConnected />)
  expect(screen.getByRole("heading", { level: 3 }).textContent).toBe("No Cloudflare account is connected")
  expect(screen.getByRole("link", { name: "Connect an account" }).getAttribute("href")).toBe("/cloudflare")
})
