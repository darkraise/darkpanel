import { useState } from "react"
import { act, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test } from "vitest"
import * as fx from "@/modules/baseline-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import { FleetLoading, FleetView, NoHosts } from "./fleet-view"
import type { Row } from "./types"

const NOW = Date.parse(fx.baselineNow)

function show(hosts: Row[], { offline = [], filter: first = "" }: { offline?: string[]; filter?: string } = {}) {
  let read: (rows: Row[]) => void = () => undefined
  function Page() {
    const [rows, setRows] = useState(hosts)
    const [filter, setFilter] = useState(first)
    read = setRows
    return (
      <>
        <h1>Security</h1>
        <FleetView rows={rows} offline={offline} now={NOW} filter={filter} onFilter={setFilter} />
      </>
    )
  }
  // next is the answer of a later read.
  return { ...renderWithProviders(<Page />), next: (r: Row[]) => act(() => read(r)) }
}

const table = () => screen.getByRole<HTMLTableElement>("table", { name: "Hosts" })
const rows = () => [...table().rows].slice(1)
const names = () => rows().map((r) => r.cells[0]!.textContent)
const cells = () => Object.fromEntries(rows().map((r) => [r.cells[0]!.textContent, [...r.cells].slice(1).map((c) => c.textContent)]))
// pills are the pills of each host, with the status that colours them.
const pills = () => Object.fromEntries(rows().map((r) => [r.cells[0]!.textContent, [...r.querySelectorAll<HTMLElement>("[data-status]")].map((p) => [p.textContent, p.dataset.status])]))
const linkOf = (name: string) => screen.getByRole("link", { name }).getAttribute("href")

describe("the hosts", () => {
  test("stand with their counts and worst finding, the worst host first", async () => {
    const { container } = show(fx.fleetDefault)
    expect([...table().rows[0]!.cells].map((c) => c.textContent)).toEqual(["Host", "Critical", "High", "Medium", "Low", "Worst finding", "Unknown", "Checked"])
    expect(cells()).toEqual({
      "web-1": ["1", "3", "4", "2", "Redis (6379/tcp) is open to everybody", "1", "3 h ago"],
      "web-2": ["1", "3", "4", "2", "Redis (6379/tcp) is open to everybodyNot confirmed", "9", "40 min ago"],
      "db-1": ["0", "7", "1", "0", "3 accounts can sign in over SSH with a password", "1", "5 h ago"],
      "edge-1": ["0", "0", "1", "1", "A restart has been due for 3 days", "0", "3 h agoChecking"],
      "cache-1": ["0", "0", "0", "0", "12 checks unknown", "12", "3 h ago"],
      "api-1": ["0", "0", "0", "0", "Nothing open", "0", "3 h ago"],
    })
    expect(names()).toEqual(["web-1", "web-2", "db-1", "edge-1", "cache-1", "api-1"])
    expect(pills()).toEqual({
      "web-1": [],
      "web-2": [["Not confirmed", "warn"]],
      "db-1": [],
      "edge-1": [["Checking", "info"]],
      "cache-1": [["12 checks unknown", "warn"]],
      "api-1": [["Nothing open", "ok"]],
    })
    expect(screen.getAllByRole("group").map((g) => [g.getAttribute("aria-label"), /lucide-([a-z-]+)/.exec(g.querySelector("svg")!.getAttribute("class")!)?.[1]])).toEqual([
      ["Hosts with critical or high findings: 3", "shield-alert"],
      ["Hosts with unknown checks: 4", "circle-question-mark"],
      ["Hosts not checked: 0", "clock"],
    ])
    expect(linkOf("web-1")).toBe("/hosts/web-1/baseline")
    expect(screen.queryByRole("textbox")).toBeNull()
    await expectNoAxeViolations(container)
  })

  test("without a report that counts say why, and lead where something can be done", async () => {
    // An id is escaped where it stands in an address.
    const hosts = fx.fleetUnchecked.map((r) => (r.state === "old_agent" ? { ...r, hostId: "l 1" } : r))
    show(hosts, { offline: fx.fleetOffline })
    expect(cells()).toEqual({
      "build-1": ["Not checked yet", "Never"],
      "build-2": ["Offline, never checked", "Never"],
      "build-3": ["Not checked yet", "NeverWaiting"],
      "db-2": ["Check failed", "Never"],
      "legacy-1": ["Update this host's agent", "Never"],
      "mail-1": ["Not enrolled yet", "Never"],
      "lab-1": ["Turned off on this host", "12 d ago"],
      "old-1": ["Revoked", "9 d ago"],
    })
    expect(pills()).toEqual({
      "build-1": [["Not checked yet", "off"]],
      "build-2": [["Offline, never checked", "off"]],
      "build-3": [["Not checked yet", "off"], ["Waiting", "info"]],
      "db-2": [["Check failed", "warn"]],
      "legacy-1": [],
      "mail-1": [["Not enrolled yet", "off"]],
      "lab-1": [["Turned off on this host", "off"]],
      "old-1": [["Revoked", "off"]],
    })
    expect(["db-2", "legacy-1", "Update this host's agent", "mail-1", "lab-1"].map(linkOf)).toEqual(["/hosts/db-2/baseline", "/hosts/l%201", "/hosts/l%201", "/hosts/mail-1", "/hosts/lab-1/baseline"])
    await userEvent.setup().click(screen.getByRole("button", { name: "Why the check of db-2 failed" }))
    expect(screen.getAllByText("The host did not answer in time.").length).toBeGreaterThan(0)
  })

  test("with an old report do not count as having nothing open", () => {
    show(fx.fleetOld)
    expect(cells()["api-1"]).toEqual(["0", "0", "0", "0", "Nothing was open", "0", "4 d agoOld report"])
    expect(pills()).toEqual({
      "web-1": [["Old report", "warn"]],
      "edge-1": [["Old report", "warn"]],
      "cache-1": [["12 checks unknown", "warn"], ["Old report", "warn"]],
      "api-1": [["Nothing was open", "off"], ["Old report", "warn"]],
    })
  })

  // Where the table stands as cards, this label is all that names a value.
  test("carry the name of its column with each value", () => {
    show([...fx.fleetOne, ...fx.fleetUnchecked.slice(0, 1)])
    const columns = [...table().rows[0]!.cells].map((c) => c.textContent)
    expect(rows().map((r) => [...r.cells].map((c) => c.dataset.label))).toEqual([[undefined, ...columns.slice(1)], [undefined, "Report", "Checked"]])
  })
})

describe("the filter", () => {
  const ten = Array.from({ length: 10 }, (_, i) => ({ ...fx.fleetOne[0]!, hostId: `h${i}`, hostName: `Web-${i}` }))
  const field = () => screen.queryByRole<HTMLInputElement>("textbox", { name: "Filter hosts" })

  test("comes with the tenth host", () => {
    const { next } = show(ten.slice(1))
    expect(field()).toBeNull()
    next(ten)
    expect(field()).not.toBeNull()
  })

  test("narrows by name, and clearing it gives the focus back to the field", async () => {
    const { container } = show(ten)
    const user = userEvent.setup()
    await user.type(field()!, " web-3")
    expect(names()).toEqual(["Web-3"])
    await user.type(field()!, "x")
    expect(screen.getByRole("heading", { name: "No host matches “web-3x”" })).toBeTruthy()
    await expectNoAxeViolations(container)
    await user.click(screen.getByRole("button", { name: "Clear filter" }))
    expect([field()!.value, document.activeElement, rows().length]).toEqual(["", field(), 10])
  })

  test("stays with what is typed in it when a host goes, also once it is empty again", async () => {
    const { next } = show(ten)
    const user = userEvent.setup()
    await user.type(field()!, "web-3")
    next(ten.slice(1))
    expect([names(), field()?.value, document.activeElement]).toEqual([["Web-3"], "web-3", field()])
    await user.clear(field()!)
    expect([names().length, document.activeElement]).toEqual([9, field()])
  })

  test("that a page starts with shows however few hosts there are", () => {
    show(fx.fleetOne, { filter: "db" })
    expect(field()?.value).toBe("db")
  })
})

test("without a host an admin is led to the page that adds one, a member to an admin", async () => {
  const page = (admin: boolean) =>
    renderWithProviders(
      <>
        <h1>Security</h1>
        <NoHosts admin={admin} />
      </>,
    )
  const said = () => screen.getByRole("heading", { level: 3 }).parentElement!.textContent
  const { unmount, container } = page(true)
  expect([said(), linkOf("Add host")]).toEqual(["No hosts yetAdd host", "/"])
  await expectNoAxeViolations(container)
  unmount()
  page(false)
  expect(said()).toBe("No hosts yetAn admin can give you access to hosts.")
  expect(screen.queryByRole("link")).toBeNull()
})

test("while the first read is on its way there is a named place for it", () => {
  renderWithProviders(<FleetLoading />)
  const place = screen.getByRole("status", { name: "Loading the hosts" })
  expect([...place.children].map((c) => c.childElementCount)).toEqual([3, 3])
})
