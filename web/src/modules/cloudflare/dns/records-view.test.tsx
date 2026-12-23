import { useState } from "react"
import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test, vi } from "vitest"
import { expectNoAxeViolations, focusedName } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import { FIRST_VIEW, type Filter } from "./dns"
import * as fx from "./fixtures"
import { RecordsView } from "./records-view"
import type { RecordList } from "./types"

function show(list: RecordList, find: Partial<Filter> = {}) {
  const onPick = vi.fn()
  const onAdd = vi.fn()
  function Page() {
    const [view, setView] = useState({ ...FIRST_VIEW, ...find })
    return (
      <>
        <h1>Cloudflare</h1>
        <h2>example.com</h2>
        <RecordsView list={list} view={view} onView={setView} onPick={onPick} onAdd={onAdd} />
      </>
    )
  }
  return { ...renderWithProviders(<Page />), onPick, onAdd }
}

const table = () => screen.getByRole<HTMLTableElement>("table", { name: "DNS records" })
const rows = () => [...table().rows].slice(1)
const names = () => rows().map((r) => r.querySelector("td span")!.textContent)
const row = (type: string, name: string) => rows().find((r) => r.cells[1]!.textContent === type && r.querySelector("td span")!.textContent === name)!
const cells = (type: string, name: string) => [...row(type, name).cells].slice(0, 5).map((c) => c.textContent)
const count = () => screen.getByText(/^Showing /).textContent

describe("the records of a domain", () => {
  test("stand with their name, value, proxy and TTL", () => {
    show(fx.domains.default.list)
    const columns = [...table().rows[0]!.cells].map((c) => c.textContent)
    expect(columns).toEqual(["Name", "Type", "Value", "Proxy", "TTL", "Actions"])
    for (const r of rows()) expect([...r.cells].slice(0, 5).map((c) => c.dataset.label)).toEqual(columns.slice(0, 5))
    expect(cells("A", "example.com")).toEqual(["example.com", "A", "203.0.113.10", "Proxied", "Automatic"])
    expect(cells("MX", "lists.example.com")).toEqual(["lists.example.com", "MX", "10 mail.example.com", "—", "Automatic"])
    expect(cells("SRV", "_sip._tls.example.com")).toEqual(["_sip._tls.example.com", "SRV", "100 1 443 sip.example.net", "—", "1 hour"])
    expect(cells("A", "*.dev.example.com")).toEqual(["*.dev.example.com", "A", "10.20.0.5", "DNS only", "5 minutes"])
    expect(cells("CNAME", "shop.example.com")).toEqual(["shop.example.com", "CNAME", "example.com", "Proxied with another record", "5 minutes"])
    expect(count()).toBe("Showing 35 of 35 records")
  })

  test("mute the part of the name that all of them share, but not the domain itself", () => {
    show(fx.domains.default.list)
    const muted = (type: string, name: string) => row(type, name).querySelector(".text-muted-foreground:not(svg)")?.textContent
    expect([muted("A", "mail.example.com"), muted("NS", "sub.example.com"), muted("CAA", "example.com")]).toEqual([".example.com", ".example.com", undefined])
  })

  test("show the characters that nobody sees", () => {
    const text = fx.domains.default.list.records.find((r) => r.name === "_dmarc.example.com")!
    show({ ...fx.domains.default.list, records: [{ ...text, name: "a\u200bb.example.com", content: '"up\u202e"' }] })
    expect([...rows()[0]!.cells].slice(0, 3).map((c) => c.textContent)).toEqual([String.raw`a\u200bb.example.com`, "TXT", String.raw`"up\u202e"`])
  })

  test("have a cloud where visitors pass the proxy", () => {
    const icon = (type: string, name: string) => /lucide-(cloud[a-z-]*)/.exec(row(type, name).cells[3]!.querySelector("svg")!.getAttribute("class")!)![1]
    const { unmount } = show(fx.domains.default.list)
    expect([icon("A", "blog.example.com"), icon("CNAME", "shop.example.com"), icon("A", "mail.example.com")]).toEqual(["cloud", "cloud", "cloud-off"])
    unmount()
    show(fx.domains.paused.list)
    expect([row("A", "blog.example.com").cells[3]!.textContent, icon("A", "blog.example.com")]).toEqual(["DNS only while paused", "cloud-off"])
  })

  test("have no cloud where nobody passes the proxy, whatever they ask for", () => {
    const proxy = (type: string, name: string) => [row(type, name).cells[3]!.textContent, /lucide-(cloud[a-z-]*)/.exec(row(type, name).cells[3]!.querySelector("svg")!.getAttribute("class")!)![1]]
    const { unmount } = show(fx.domains.pending.list)
    expect([proxy("A", "blog.example.com"), proxy("CNAME", "shop.example.com")]).toEqual([["Proxied once active", "cloud-off"], ["DNS only", "cloud-off"]])
    unmount()
    const { records } = fx.domains.default.list
    show({ ...fx.domains.default.list, records: records.map((r) => (r.hiddenBy === "" ? r : { ...r, proxied: true })) })
    expect(proxy("A", "a.sub.example.com")).toEqual(["Not answered here", "cloud-off"])
  })

  test("say why they are locked, or who answers instead", async () => {
    show(fx.domains.default.list)
    const user = userEvent.setup()
    const tip = async (name: string) => {
      const button = screen.getByRole("button", { name })
      await user.click(button)
      const text = (await screen.findByRole("tooltip")).textContent
      await user.click(button)
      await waitFor(() => expect(screen.queryByRole("tooltip")).toBeNull())
      return [text, /lucide-([a-z]+)/.exec(button.querySelector("svg")!.getAttribute("class")!)![1]]
    }
    expect(await tip("Why the CNAME record app.example.com is locked")).toEqual(["app.example.com is a tunnel host name", "lock"])
    expect(await tip("Why the A record panel.example.com is locked")).toEqual(["panel.example.com is in use by the panel", "lock"])
    expect(await tip("Why the A record a.sub.example.com is not answered here")).toEqual(["sub.example.com is delegated to other name servers.", "info"])
    const marked = rows().filter((r) => r.querySelector("[data-status=warn]")?.textContent === "Not answered here")
    expect(marked).toEqual([row("A", "a.sub.example.com")])
    expect(screen.getAllByRole("button", { name: /is locked$/ })).toHaveLength(8)
  })

  test("have a menu that offers what each allows", async () => {
    const { onPick, container } = show(fx.domains.default.list, { kind: "A" })
    const user = userEvent.setup()
    const open = async (record: string) => {
      await user.click(screen.getByRole("button", { name: `Actions for the ${record}` }))
      const menu = await screen.findByRole("menu")
      return within(menu).getAllByRole("menuitem")
    }
    const said = (items: HTMLElement[]) => items.map((i) => [i.textContent, i.getAttribute("aria-disabled") === "true"])

    await expectNoAxeViolations(container)
    const free = await open("A record mail.example.com")
    expect(said(free)).toEqual([["Details", false], ["Edit", false], ["Delete", false]])
    await user.click(free[2]!)
    const record = fx.domains.default.list.records.find((r) => r.type === "A" && r.name === "mail.example.com")
    expect(onPick.mock.calls).toEqual([[record, "delete"]])
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull())

    const panel = await open("A record panel.example.com")
    expect(said(panel)).toEqual([["Details", false], ["Edit", false], ["DeleteIn use by the panel", true], ["Open Panel exposure", false]])
    expect(panel[3]!.getAttribute("href")).toBe("/hosts/01JE00000000000000000000H1/panel")
    await user.click(panel[2]!)
    expect(onPick).toHaveBeenCalledOnce()
    await user.click(panel[0]!)
    expect(onPick.mock.lastCall![1]).toBe("details")
  })

  test("of a domain that cannot be changed only have details", async () => {
    show(fx.domains.names.list, { text: "mail." })
    await userEvent.click(screen.getByRole("button", { name: "Actions for the A record mail.example.com" }))
    expect((await screen.findAllByRole("menuitem")).map((i) => i.textContent)).toEqual(["Details"])
  })
})

describe("the list", () => {
  test("is narrowed by a text and a type, and says how many of how many are left", async () => {
    show(fx.domains.default.list)
    const user = userEvent.setup()
    await user.type(screen.getByRole("textbox", { name: "Find records" }), "bücher")
    expect(names()).toEqual(["xn--bcher-kva.example.com"])
    expect(count()).toBe("Showing 1 of 35 records")
    await user.clear(screen.getByRole("textbox", { name: "Find records" }))
    await user.click(screen.getByRole("combobox", { name: "Type" }))
    const kinds = await screen.findAllByRole("option")
    expect(kinds.map((o) => o.textContent)).toEqual(["All types", "A", "AAAA", "CAA", "CNAME", "LOC", "MX", "NAPTR", "NS", "SRV", "SSHFP", "TLSA", "TXT"])
    await user.click(kinds.find((o) => o.textContent === "NS")!)
    expect(rows().map((r) => r.cells[2]!.textContent)).toEqual(["ns1.example.net", "ns2.example.net"])
    await user.click(screen.getByRole("combobox", { name: "Type" }))
    await user.click(await screen.findByRole("option", { name: "All types" }))
    expect(count()).toBe("Showing 35 of 35 records")
  })

  test("without a match offers to clear the filter, and the focus goes to its field", async () => {
    const { container } = show(fx.domains.default.list, { text: "intranet", kind: "A" })
    expect(screen.getByRole("heading", { level: 3 }).textContent).toBe("No record matches")
    await expectNoAxeViolations(container)
    await userEvent.click(screen.getByRole("button", { name: "Clear" }))
    expect(rows()).toHaveLength(35)
    expect(focusedName()).toBe("Find records")
  })

  test("without a match in a part of the domain says that the rest was not searched", () => {
    const { unmount } = show(fx.domains.large.list, { text: "intranet" })
    expect(screen.getByRole("heading", { level: 3 }).parentElement!.textContent).toContain("No record matchesOnly the first 5,000 records of this domain were searched.")
    unmount()
    show(fx.domains.default.list, { text: "intranet" })
    expect(screen.queryByText(/were searched/)).toBeNull()
  }, 20_000)

  test("shows a hundred at a time, and begins again when the filter changes", async () => {
    show(fx.domains.many.list)
    const user = userEvent.setup()
    expect([rows().length, count()]).toEqual([100, "Showing 100 of 171 records"])
    await user.click(screen.getByRole("button", { name: "Show more" }))
    expect([rows().length, count()]).toEqual([171, "Showing 171 of 171 records"])
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull()
    await user.type(screen.getByRole("textbox", { name: "Find records" }), "t")
    expect(rows()).toHaveLength(100)
  })

  test("without records offers to add the first, where that is allowed", async () => {
    const { onAdd, unmount } = show(fx.domains.empty.list)
    expect(screen.getByRole("heading", { level: 3 }).textContent).toBe("No records yet")
    expect(screen.queryByRole("textbox")).toBeNull()
    await userEvent.click(screen.getByRole("button", { name: "Add record" }))
    expect(onAdd).toHaveBeenCalledOnce()
    unmount()
    show({ ...fx.domains.empty.list, zone: fx.domains.pending.list.zone })
    expect(screen.queryByRole("button")).toBeNull()
  })
})
