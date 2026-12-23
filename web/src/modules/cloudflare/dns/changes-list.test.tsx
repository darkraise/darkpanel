import { screen } from "@testing-library/react"
import { expect, test } from "vitest"
import { formatTime } from "@/lib/format"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import { ChangesList } from "./changes-list"
import * as fx from "./fixtures"

const { changes } = fx.domains.default.details

test("the changes stand with what they did, when, and how they ended, and lead to their page", async () => {
  const { container } = renderWithProviders(<ChangesList changes={changes} />)
  const [head, ...rows] = screen.getByRole<HTMLTableElement>("table", { name: "Recent changes" }).rows
  const columns = [...head!.cells].map((c) => c.textContent)
  expect(columns).toEqual(["Name", "Change", "When", "State", "Actions"])
  for (const r of rows) expect([...r.cells].slice(0, 4).map((c) => c.dataset.label)).toEqual(columns.slice(0, 4))
  expect(rows.map((r) => [...r.cells].slice(0, 4).map((c) => c.textContent))).toEqual(
    [
      ["vpn.example.com", "Add A record", "Needs repair"],
      ["old.example.com", "Deleted A record", "Completed"],
      ["ftp.example.com", "Deleted CNAME record", "Completed"],
      ["blog.example.com", "Changed A record", "Completed"],
      ["relay.example.com", "Added A record", "Completed"],
      ["lists.example.com", "Changed MX record", "Completed"],
      ["beta.example.com", "Added A record", "Reverted"],
      ["xn--bcher-kva.example.com", "Added A record", "Completed"],
      ["www.example.com", "Added CNAME record", "Completed"],
      ["app.example.com", "Added CNAME record", "Completed"],
    ].map(([name, change, state], i) => [name, change, formatTime(changes[i]!.at), state]),
  )
  expect(rows.map((r) => r.querySelector<HTMLElement>("[data-status]")!.dataset.status)).toEqual(["error", "ok", "ok", "ok", "ok", "ok", "off", "ok", "ok", "ok"])
  expect(screen.getByRole("link", { name: `View change: Add A record vpn.example.com, ${formatTime(changes[0]!.at)}` }).getAttribute("href")).toBe(`/changes/${changes[0]!.changeId}`)
  expect(screen.getByText("Changes made at Cloudflare are not listed.")).toBeTruthy()
  await expectNoAxeViolations(container)
})

test("a domain that was not changed here says so", () => {
  renderWithProviders(<ChangesList changes={[]} />)
  expect(screen.getByRole("heading", { level: 3 }).textContent).toBe("No changes made here yet")
  expect(screen.queryByRole("table")).toBeNull()
  expect(screen.getByText("Changes made at Cloudflare are not listed.")).toBeTruthy()
})
