import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import { formatTime } from "@/lib/format"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import * as fx from "./fixtures"
import { RecordDetails } from "./record-details"
import type { DnsRecord } from "./types"

const { zone, records } = fx.domains.default.list
const recordOf = (type: string, name: string) => records.find((r) => r.type === type && r.name === name)!
const show = (record: DnsRecord) => renderWithProviders(<RecordDetails record={record} zone={zone} />)
const value = () => screen.getByLabelText("Value").textContent
const facts = () => Object.fromEntries([...document.querySelectorAll("dl > div")].map((f) => [f.querySelector("dt")!.textContent, f.querySelector("dd")!.textContent]))

test("a record is shown with all that is known of it", async () => {
  const srv = recordOf("SRV", "_sip._tls.example.com")
  const { container } = show(srv)
  expect(value()).toBe("1 443 sip.example.net")
  expect(facts()).toEqual({
    Type: "SRV", Priority: "100", Weight: "1", Port: "443", Target: "sip.example.net", TTL: "1 hour", Proxy: "—", Comment: "—", Added: formatTime(srv.createdOn), Changed: formatTime(srv.modifiedOn),
  })
  expect(screen.getByLabelText<HTMLInputElement>("Record ID").value).toBe(srv.id)
  expect([screen.queryByRole("note"), screen.queryByRole("link")]).toEqual([null, null])
  await expectNoAxeViolations(container)
})

test("the value of a CAA record is an authority or an address for reports", () => {
  const caa = records.filter((r) => r.type === "CAA")
  const { unmount } = show(caa[0]!)
  expect(facts()).toMatchObject({ Flags: "0", Tag: "issue", Authority: "letsencrypt.org" })
  unmount()
  show(caa[1]!)
  expect(facts()).toMatchObject({ Tag: "iodef", "Report to": "mailto:security@example.com" })
})

test("a change that was made here is linked, and one at Cloudflare is not claimed", () => {
  const { unmount } = show(recordOf("CNAME", "www.example.com"))
  expect(facts()).toMatchObject({ Proxy: "Proxied", TTL: "Automatic" })
  expect(screen.getByText(/^Added by Darkpanel\./)).toBeTruthy()
  expect(screen.getByRole("link", { name: "View change" }).getAttribute("href")).toBe(`/changes/${recordOf("CNAME", "www.example.com").changeId}`)
  unmount()
  show(recordOf("A", "mail.example.com"))
  expect(screen.queryByText(/Added by/)).toBeNull()
})

test("a locked record says first why, and where it is managed", () => {
  const { unmount } = show(recordOf("CNAME", "app.example.com"))
  expect(screen.getByRole("note").textContent).toBe("app.example.com is a tunnel host name; managed on the page Hostnames")
  expect(screen.getByRole("link", { name: "Hostnames" }).getAttribute("href")).toBe("/cloudflare/hostnames")
  unmount()
  show(recordOf("AAAA", "api.example.com"))
  expect(screen.getByRole("note").textContent).toBe("Cloudflare manages this record")
})

test("characters that nobody sees are shown, and a copy holds the text as it is", async () => {
  const user = userEvent.setup()
  const text = recordOf("TXT", "_dmarc.example.com")
  show({ ...text, content: '"a\u202eb"', comment: "Ask Mia first\u202e" })
  expect([value(), facts().Comment]).toEqual([String.raw`"a\u202eb"`, String.raw`Ask Mia first\u202e`])
  await user.click(screen.getByRole("button", { name: "Copy value" }))
  await waitFor(async () => expect(await navigator.clipboard.readText()).toBe('"a\u202eb"'))
})

test("a text is copied as it can be typed", async () => {
  const user = userEvent.setup()
  show(recordOf("TXT", "_dmarc.example.com"))
  await user.click(screen.getByRole("button", { name: "Copy value" }))
  await waitFor(async () => expect(await navigator.clipboard.readText()).toBe("v=DMARC1; p=quarantine; rua=mailto:dmarc@example.com"))
})
