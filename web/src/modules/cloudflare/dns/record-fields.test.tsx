import { useState } from "react"
import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test } from "vitest"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import { FORM_KINDS } from "./dns"
import * as fx from "./fixtures"
import { draftOf, NEW_RECORD, ttlOptions, type RecordDraft, type RecordErrors } from "./record-draft"
import { RecordFields } from "./record-fields"
import type { DnsRecord, Zone } from "./types"

const zone = fx.domains.default.list.zone
const recordOf = (type: string, name: string) => fx.domains.default.list.records.find((r) => r.type === type && r.name === name)!

interface Shown {
  draft?: Partial<RecordDraft>
  record?: DnsRecord
  errors?: RecordErrors
  of?: Zone
}

function show({ draft, record, errors = {}, of = zone }: Shown = {}) {
  let typed: RecordDraft
  function Form() {
    const [now, setNow] = useState<RecordDraft>({ ...(record === undefined ? NEW_RECORD : draftOf(record, of)), ...draft })
    typed = now
    return (
      <form>
        <RecordFields id="f" zone={of} draft={now} record={record} errors={errors} onChange={(c) => setNow({ ...now, ...c })} below={<p>below the address</p>} />
      </form>
    )
  }
  return { ...renderWithProviders(<Form />), typed: () => typed }
}

const field = (label: string) => screen.getByLabelText<HTMLInputElement>(label)
const labels = () => [...document.querySelectorAll("form label")].map((l) => l.textContent)
const noteOf = (label: string) => document.getElementById(field(label).getAttribute("aria-describedby") ?? "")?.textContent
async function choose(label: string, option: string) {
  const user = userEvent.setup()
  const box = screen.getByRole("combobox", { name: label })
  await user.click(box)
  await user.click(await screen.findByRole("option", { name: option }))
  await waitFor(() => expect(document.activeElement).toBe(box))
}

describe("a new record", () => {
  test.each<[type: RecordDraft["type"], fields: string[]]>([
    ["A", ["IPv4 address", "Send traffic through Cloudflare"]],
    ["AAAA", ["IPv6 address", "Send traffic through Cloudflare"]],
    ["CNAME", ["Target", "Send traffic through Cloudflare"]],
    ["MX", ["Mail server", "Priority"]],
    ["TXT", ["Text"]],
    ["SRV", ["Priority", "Weight", "Port", "Target"]],
    ["CAA", ["Applies to", "Authority", "Strict"]],
    ["NS", ["Name server"]],
  ])("of the kind %s asks for what that kind needs", async (type, fields) => {
    const { container, typed } = show()
    if (type !== "A") await choose("Type", type)
    expect(typed().type).toBe(type)
    expect(labels()).toEqual(["Type", "Name", ...fields, "TTL", "Comment"])
    expect(screen.queryByText("below the address") !== null).toBe(type === "A" || type === "AAAA")
    await expectNoAxeViolations(container)
  })

  test("can be of the eight kinds with a form", async () => {
    show()
    await userEvent.click(screen.getByRole("combobox", { name: "Type" }))
    expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual([...FORM_KINDS])
  })

  test("shows the full name that comes of the typed one", async () => {
    const { typed } = show()
    expect(noteOf("Name")).toBe("Full name: example.com")
    await userEvent.type(field("Name"), "Bücher")
    expect([typed().name, noteOf("Name")]).toEqual(["Bücher", "Full name: xn--bcher-kva.example.com"])
  })

  test("asks for no TTL while it is proxied", async () => {
    const { typed } = show()
    expect(noteOf("Send traffic through Cloudflare")).toBe("HTTP and HTTPS only. Hides the server address.")
    await userEvent.click(field("Send traffic through Cloudflare"))
    expect([typed().proxied, labels().includes("TTL")]).toEqual([true, false])
    // The choice is kept for the kinds that have it, and means nothing to the others.
    await choose("Type", "NS")
    expect(labels()).toContain("TTL")
  })

  test("of a paused domain is proxied later", () => {
    show({ of: fx.domains.paused.list.zone })
    expect(noteOf("Send traffic through Cloudflare")).toBe("Takes effect when the domain is no longer paused at Cloudflare.")
  })

  test("has the TTL that is chosen", async () => {
    const { typed } = show()
    await choose("TTL", "5 minutes")
    expect(typed().ttl).toBe("300")
  })

  test("for certificates names an authority, and for reports an address", async () => {
    const { typed } = show({ draft: { type: "CAA" } })
    expect(field("Authority").value).toBe("letsencrypt.org")
    await userEvent.clear(field("Authority"))
    await userEvent.type(field("Authority"), "sectigo.com")
    await choose("Applies to", "Wildcard certificates")
    expect(typed()).toMatchObject({ tag: "issuewild", value: "sectigo.com" })
    await choose("Applies to", "Reports of refused requests")
    expect([typed().tag, field("Report to").value]).toEqual(["iodef", ""])
    expect(noteOf("Report to")).toBe("An address that begins with mailto:, http: or https:")
    await userEvent.type(field("Report to"), "mailto:a@example.com")
    await choose("Applies to", "Certificates")
    expect([typed().tag, field("Authority").value]).toEqual(["issue", "sectigo.com"])
    await choose("Applies to", "Reports of refused requests")
    expect(field("Report to").value).toBe("mailto:a@example.com")
    await userEvent.click(field("Strict"))
    expect(typed().strict).toBe(true)
  })
})

describe("a record that is changed", () => {
  test("keeps its type and opens with what it holds", async () => {
    const { container } = show({ record: recordOf("SRV", "_sip._tls.example.com") })
    expect(screen.getByText("Type: SRV")).toBeTruthy()
    expect(screen.getByText("To change the type, delete this record and add a new one.")).toBeTruthy()
    expect(labels()).toEqual(["Name", "Priority", "Weight", "Port", "Target", "TTL", "Comment"])
    expect(["Name", "Priority", "Weight", "Port", "Target"].map((l) => field(l).value)).toEqual(["_sip._tls", "100", "1", "443", "sip.example.net"])
    expect(screen.getByRole("combobox", { name: "TTL" }).textContent).toBe("1 hour")
    await expectNoAxeViolations(container)
  })

  test("has a text as it can be typed, and is strict by one of its flags", () => {
    expect(draftOf(recordOf("TXT", "_dmarc.example.com"), zone).content).toBe("v=DMARC1; p=quarantine; rua=mailto:dmarc@example.com")
    expect([0, 1, 128, 129].map((flags) => draftOf({ ...recordOf("CAA", "example.com"), flags }, zone).strict)).toEqual([false, false, true, true])
  })

  test("whose value cannot be proxied can be once it has another", async () => {
    const { typed } = show({ record: recordOf("A", "*.dev.example.com") })
    expect([field("Send traffic through Cloudflare").disabled, noteOf("Send traffic through Cloudflare")]).toEqual([true, "Cloudflare cannot proxy this record."])
    await userEvent.type(field("IPv4 address"), "0")
    await userEvent.click(field("Send traffic through Cloudflare"))
    expect(typed().proxied).toBe(true)
    // With the old value again, the tick has to come off.
    await userEvent.type(field("IPv4 address"), "{Backspace}")
    expect(noteOf("Send traffic through Cloudflare")).toBe("Cloudflare cannot proxy this record.")
    await userEvent.click(field("Send traffic through Cloudflare"))
    expect([typed().proxied, field("Send traffic through Cloudflare").disabled]).toEqual([false, true])
  })

  test("keeps the authority it has while another use of the record is tried", async () => {
    const { unmount } = show({ record: { ...recordOf("CAA", "example.com"), value: "digicert.com", content: '0 issue "digicert.com"' } })
    await choose("Applies to", "Reports of refused requests")
    await choose("Applies to", "Certificates")
    expect(field("Authority").value).toBe("digicert.com")
    unmount()
    // One for reports has none, and nobody is to overlook one that was filled in.
    show({ record: fx.domains.default.list.records.find((r) => r.tag === "iodef")! })
    expect(field("Report to").value).toBe("mailto:security@example.com")
    await choose("Applies to", "Certificates")
    expect(field("Authority").value).toBe("")
  })

  test("and that is in use has only its TTL and its comment, under the reason", () => {
    const { unmount } = show({ record: recordOf("A", "agents.example.com") })
    expect(labels()).toEqual(["TTL", "Comment"])
    expect(screen.getByRole("note").textContent).toMatch(/^agents\.example\.com is in use by the agents of db-1, vps-1, web-1 and 4 more; enroll them again /)
    expect(screen.queryByText("below the address")).toBeNull()
    unmount()
    show({ record: recordOf("A", "panel.example.com") })
    expect(labels()).toEqual(["Comment"])
    expect(screen.getByRole("link", { name: "Panel exposure" }).getAttribute("href")).toBe("/hosts/01JE00000000000000000000H1/panel")
  })

  test("names the characters in it that nobody sees", async () => {
    const { typed } = show({ record: recordOf("A", "ssh.example.com") })
    expect(noteOf("Comment")).toBe(String.raw`Holds characters that are not seen: \u202e`)
    // What is not touched stays as it is.
    expect(typed().comment).toBe("Ask Mia first\u202e")
    await userEvent.clear(field("Comment"))
    expect(noteOf("Comment")).toBe("Seen in Darkpanel and in your Cloudflare account. At most 100 characters.")
  })
})

test.each<[field: keyof RecordErrors, label: string, draft: Partial<RecordDraft>]>([
  ["name", "Name", {}],
  ["content", "IPv4 address", {}],
  ["content", "Text", { type: "TXT" }],
  ["priority", "Priority", { type: "MX" }],
  ["priority", "Priority", { type: "SRV" }],
  ["weight", "Weight", { type: "SRV" }],
  ["port", "Port", { type: "SRV" }],
  ["target", "Target", { type: "SRV" }],
  ["flags", "Strict", { type: "CAA" }],
  ["tag", "Applies to", { type: "CAA" }],
  ["value", "Authority", { type: "CAA" }],
  ["ttl", "TTL", {}],
  ["proxied", "Send traffic through Cloudflare", {}],
  ["comment", "Comment", {}],
])("an error at %s stands under %s", (name, label, draft) => {
  show({ draft, errors: { [name]: "is wrong" } })
  const wrong = screen.getByLabelText(label)
  expect(wrong.getAttribute("aria-invalid")).toBe("true")
  expect(document.getElementById(wrong.getAttribute("aria-describedby")!)!.textContent).toBe("is wrong")
  expect(document.querySelectorAll("form [aria-invalid=true]")).toHaveLength(1)
})

test("the TTL can stay what it is", () => {
  expect(ttlOptions("300").map(([, label]) => label)).toEqual([
    "Automatic", "1 minute", "2 minutes", "5 minutes", "10 minutes", "15 minutes", "30 minutes", "1 hour", "2 hours", "5 hours", "12 hours", "1 day",
  ])
  expect(ttlOptions("4000").slice(7, 10)).toEqual([["3600", "1 hour"], ["4000", "4000 seconds"], ["7200", "2 hours"]])
})
