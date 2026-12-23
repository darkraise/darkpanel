/// <reference types="node" />
import { readFileSync } from "node:fs"
import { useState } from "react"
import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test, vi } from "vitest"
import { actionPath, inputsOf, refusedWith, stubDns } from "@/test/dns-stubs"
import { renderWithProviders, type StubHandler, type StubResponse } from "@/test/utils"
import { FORM_KINDS, type RecordReview } from "./dns"
import * as fx from "./fixtures"
import { inputOf, NEW_RECORD } from "./record-draft"
import { RecordForm } from "./record-form"
import type { DnsRecord } from "./types"

const { zone, records } = fx.domains.default.list
const recordOf = (type: string, name: string) => records.find((r) => r.type === type && r.name === name)!
const CREATE = "cloudflare.record.create"
const UPDATE = "cloudflare.record.update"

function show(record?: DnsRecord, own: Record<string, StubHandler> = {}) {
  const calls = stubDns("default", own)
  const onReview = vi.fn<(review: RecordReview) => void>()
  let hide!: (hidden: boolean) => void
  function Page() {
    const [hidden, setHidden] = useState(false)
    hide = setHidden
    return <RecordForm zone={zone} record={record} hidden={hidden} onCancel={() => undefined} onReview={onReview} />
  }
  const page = renderWithProviders(<Page />)
  return { ...page, calls, onReview, hide: (hidden: boolean) => act(() => hide(hidden)), user: userEvent.setup() }
}

type User = ReturnType<typeof userEvent.setup>
const field = (label: string) => screen.getByLabelText<HTMLInputElement>(label)
const send = (user: User) => user.click(screen.getByRole("button", { name: "Review change" }))
const noteOf = (el: HTMLElement) => document.getElementById(el.getAttribute("aria-describedby") ?? "")?.textContent
async function fill(user: User, label: string, text: string) {
  await user.clear(field(label))
  if (text !== "") await user.type(field(label), text)
}
async function choose(user: User, label: string, option: string) {
  await user.click(screen.getByRole("combobox", { name: label }))
  await user.click(await screen.findByRole("option", { name: option }))
}

test("a name is planned as Cloudflare holds it, once and with the domain", async () => {
  const { user, calls, onReview } = show()
  await fill(user, "IPv4 address", " 203.0.113.7 ")
  for (const [i, [typed, name]] of [["bücher", "xn--bcher-kva.example.com"], ["@", "example.com"], ["", "example.com"], ["www.example.com", "www.example.com"]].entries()) {
    await fill(user, "Name", typed!)
    await send(user)
    await waitFor(() => expect(onReview).toHaveBeenCalledTimes(i + 1))
    expect(inputsOf(calls, CREATE)[i], typed).toEqual({ zone: zone.id, type: "A", name, content: "203.0.113.7", proxied: false, ttl: 1, comment: "" })
  }
  expect(onReview.mock.calls[0]![0]).toMatchObject({ action: CREATE, title: "Add A record xn--bcher-kva.example.com", done: "Record added", plan: { action: CREATE } })
})

test("a new record has the fields of its kind, whatever was typed for another", () => {
  const draft = { ...NEW_RECORD, name: "x", content: "Mail.example.net", priority: "10", weight: "5", port: "443", target: "sip.bücher.example", proxied: true, strict: true, ttl: "300", comment: "why" }
  const own = Object.fromEntries(
    FORM_KINDS.map((type) => {
      const { zone: z, type: t, name, comment, ...rest } = inputOf({ ...draft, type }, zone)!
      expect([z, t, name, comment]).toEqual([zone.id, type, "x.example.com", "why"])
      return [type, rest]
    }),
  )
  const [content, proxied, ttl] = [draft.content, true, 300]
  expect(own).toEqual({
    A: { content, proxied }, AAAA: { content, proxied }, CNAME: { content, proxied },
    MX: { content, priority: 10, ttl }, TXT: { content, ttl }, NS: { content, ttl },
    SRV: { priority: 10, weight: 5, port: 443, target: "sip.xn--bcher-kva.example", ttl },
    CAA: { flags: 128, tag: "issue", value: "letsencrypt.org", ttl },
  })
})

describe("a record that is changed", () => {
  test("sends what differs, and is not planned while nothing does", async () => {
    const mail = recordOf("A", "mail.example.com")
    const { user, calls, onReview } = show(mail)
    await send(user)
    expect(screen.getByRole("alert").textContent).toBe("Nothing to change.")
    expect(inputsOf(calls, UPDATE)).toEqual([])
    await fill(user, "IPv4 address", "203.0.113.99")
    expect(screen.queryByRole("alert")).toBeNull()
    await send(user)
    await waitFor(() => expect(onReview).toHaveBeenCalledTimes(1))
    await fill(user, "IPv4 address", mail.content)
    await fill(user, "Name", "post")
    await choose(user, "TTL", "5 minutes")
    await send(user)
    await waitFor(() => expect(onReview).toHaveBeenCalledTimes(2))
    // A proxied record has no TTL of its own.
    await user.click(field("Send traffic through Cloudflare"))
    await send(user)
    await waitFor(() => expect(onReview).toHaveBeenCalledTimes(3))
    const own = { zone: zone.id, record: mail.id, name: mail.name }
    expect(inputsOf(calls, UPDATE)).toEqual([
      { ...own, content: "203.0.113.99" },
      { ...own, newName: "post.example.com", ttl: 300 },
      { ...own, newName: "post.example.com", proxied: true },
    ])
    expect(onReview.mock.calls[0]![0]).toMatchObject({ title: "Change mail.example.com", done: "Record changed", record: mail })
  })

  test("into what is only written otherwise says so as well, and is not reviewed", async () => {
    const lists = recordOf("MX", "lists.example.com")
    // The answer of the controller to this very input.
    const { user, calls, onReview } = show(lists, { [actionPath(UPDATE, "plan")]: { body: fx.plans.same } })
    await fill(user, "Mail server", "Mail.example.com.")
    await send(user)
    expect((await screen.findByRole("alert")).textContent).toBe("Nothing to change.")
    expect(inputsOf(calls, UPDATE)).toEqual([{ zone: zone.id, record: lists.id, name: lists.name, content: "Mail.example.com." }])
    expect(onReview).not.toHaveBeenCalled()
    expect(screen.getByRole("button", { name: "Review change" }).getAttribute("aria-busy")).toBe("false")
  })

  test("and whose own name repeats the domain is called by it, and can get the name that was meant", async () => {
    const doubled = { ...recordOf("A", "mail.example.com"), name: "www.example.com.example.com" }
    const { user, calls } = show(doubled)
    expect([field("Name").value, noteOf(field("Name"))]).toEqual(["www.example.com", "Full name: www.example.com.example.com"])
    await send(user)
    expect(screen.getByRole("alert").textContent).toBe("Nothing to change.")
    await fill(user, "Name", "www")
    expect(noteOf(field("Name"))).toBe("Full name: www.example.com")
    await send(user)
    await waitFor(() => expect(inputsOf(calls, UPDATE)).toEqual([{ zone: zone.id, record: doubled.id, name: doubled.name, newName: "www.example.com" }]))
  })

  test("and that is in use holds its TTL and its comment only", async () => {
    const agents = recordOf("A", "agents.example.com")
    const renamed = "the record is named api.example.com now"
    const { user, calls } = show(agents, { [actionPath(UPDATE, "plan")]: refusedWith(400, "request.invalid_input", renamed, [{ path: "/name", message: renamed }]) })
    expect([...document.querySelectorAll("form label")].map((l) => l.textContent)).toEqual(["TTL", "Comment"])
    await choose(user, "TTL", "5 minutes")
    await send(user)
    // What belongs to a field that is not there stands above the buttons.
    expect((await screen.findByRole("alert")).textContent).toBe(renamed)
    expect(inputsOf(calls, UPDATE)).toEqual([{ zone: zone.id, record: agents.id, name: agents.name, ttl: 300 }])
  })

  test("a field that should hold a number and does not is not sent", async () => {
    const { user, calls } = show(recordOf("SRV", "_sip._tls.example.com"))
    await fill(user, "Priority", "")
    await fill(user, "Port", "70000")
    await send(user)
    expect([field("Priority"), field("Weight"), field("Port")].map((f) => [f.getAttribute("aria-invalid"), noteOf(f)])).toEqual([
      ["true", "a number from 0 to 65535 is expected here"],
      ["false", undefined],
      ["true", "a number from 0 to 65535 is expected here"],
    ])
    await waitFor(() => expect(document.activeElement).toBe(field("Priority")))
    expect(inputsOf(calls, UPDATE)).toEqual([])
  })
})

test("what is corrected while the plan is made opens no review of the mistake", async () => {
  let answer: (reply: StubResponse) => void = () => undefined
  const { user, calls, onReview } = show(undefined, { [actionPath(CREATE, "plan")]: () => new Promise((resolve) => (answer = resolve)) })
  await fill(user, "IPv4 address", "203.0.113.7")
  await send(user)
  await screen.findByRole("button", { name: "Review change", busy: true })
  await user.type(field("IPv4 address"), "9")
  expect(screen.queryByRole("button", { name: "Review change", busy: true })).toBeNull()
  await act(async () => answer({ body: fx.plans.create }))
  expect(onReview).not.toHaveBeenCalled()
  await send(user)
  await waitFor(() => expect(inputsOf(calls, CREATE)).toHaveLength(2))
  await act(async () => answer({ body: fx.plans.create }))
  await waitFor(() => expect(onReview.mock.calls.map(([review]) => review.input.content)).toEqual(["203.0.113.79"]))
})

describe("what the controller refuses", () => {
  // As its own tests write them.
  const refusals = JSON.parse(readFileSync("../internal/modules/cloudflare/records/testdata/refusals.json", "utf8")) as { code: string; path: string; text: string }[]
  const LABELS: Record<string, [label: string, record: DnsRecord]> = {
    "/name": ["Name", recordOf("A", "mail.example.com")],
    "/newName": ["Name", recordOf("A", "mail.example.com")],
    "/content": ["IPv4 address", recordOf("A", "mail.example.com")],
    "/proxied": ["Send traffic through Cloudflare", recordOf("A", "mail.example.com")],
    "/priority": ["Priority", recordOf("SRV", "_sip._tls.example.com")],
    "/weight": ["Weight", recordOf("SRV", "_sip._tls.example.com")],
    "/port": ["Port", recordOf("SRV", "_sip._tls.example.com")],
    "/target": ["Target", recordOf("SRV", "_sip._tls.example.com")],
    "/flags": ["Strict", recordOf("CAA", "example.com")],
    "/tag": ["Applies to", recordOf("CAA", "example.com")],
    "/value": ["Authority", recordOf("CAA", "example.com")],
  }

  test.each([...new Set(refusals.map((r) => r.path))].filter((path) => path !== ""))("at %s stands under its field", async (path) => {
    const [label, record] = LABELS[path]!
    let reply: StubResponse = {}
    const { user } = show(record, { [actionPath(UPDATE, "plan")]: () => reply })
    await user.type(field("Comment"), "x")
    for (const { code, text } of refusals.filter((r) => r.path === path)) {
      reply = refusedWith(400, code, text, [{ path, message: text }])
      await send(user)
      await waitFor(() => expect(noteOf(screen.getByLabelText(label)), text).toBe(text))
      expect(screen.getByLabelText(label).getAttribute("aria-invalid")).toBe("true")
      expect(screen.queryByRole("alert")).toBeNull()
    }
  })

  test("at no field stands above the buttons, and the page it ends with is a link", async () => {
    let reply: StubResponse = {}
    const { user } = show(recordOf("A", "mail.example.com"), { [actionPath(UPDATE, "plan")]: () => reply })
    await user.type(field("Comment"), "x")
    for (const { code, text } of refusals.filter((r) => r.path === "")) {
      reply = refusedWith(409, code, text)
      const [, said = text, title, page] = /^(.*; managed on the page )"(.+)" \((.+)\)$/.exec(text) ?? []
      await send(user)
      await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(`${said}${title ?? ""}`))
      expect(within(screen.getByRole("alert")).queryByRole("link")?.getAttribute("href"), text).toBe(page)
    }
  })
})

describe("the address of a host", () => {
  const ADDRESSES = "GET /api/v1/hosts/h-vps-1/resources/hostinfo/summary"
  async function ask(reply: StubHandler, type?: string) {
    const page = show(undefined, { [ADDRESSES]: reply })
    if (type !== undefined) await choose(page.user, "Type", type)
    await page.user.click(await screen.findByRole("button", { name: "Use a host's address" }))
    await page.user.click(await screen.findByRole("menuitem", { name: "vps-1" }))
    return page
  }
  const own = (publicAddresses?: string[] | null) => ({ body: { hostname: "vps-1", publicAddresses } })

  test.each<[type: string | undefined, label: string, address: string]>([
    [undefined, "IPv4 address", "203.0.113.7"],
    ["AAAA", "IPv6 address", "2001:db8::7"],
  ])("fills the field of the kind %s, which has the focus then", async (type, label, address) => {
    await ask(own(["203.0.113.7", "2001:db8::7"]), type)
    await waitFor(() => expect(field(label).value).toBe(address))
    await waitFor(() => expect(document.activeElement).toBe(field(label)))
    expect(screen.queryByRole("combobox", { name: "Address of vps-1" })).toBeNull()
  })

  test("can be another one where it has several", async () => {
    const { user } = await ask(own(["203.0.113.7", "203.0.113.8"]))
    await waitFor(() => expect(field("IPv4 address").value).toBe("203.0.113.7"))
    await choose(user, "Address of vps-1", "203.0.113.8")
    expect(field("IPv4 address").value).toBe("203.0.113.8")
    // They are none of the next kind.
    await choose(user, "Type", "AAAA")
    expect(screen.queryByRole("combobox", { name: "Address of vps-1" })).toBeNull()
  })

  // slow asks vps-1, whose answer waits for reply.
  async function slow() {
    let answer: (reply: StubResponse) => void = () => undefined
    const page = await ask(() => new Promise((resolve) => (answer = resolve)))
    expect(await screen.findByRole("button", { name: "Asking vps-1", busy: true })).toBeTruthy()
    return { ...page, reply: (reply: StubResponse) => act(async () => answer(reply)) }
  }

  test("is waited for, and leaves the focus to whoever typed on", async () => {
    const { user, reply } = await slow()
    await user.type(field("Comment"), "why")
    await reply(own(["203.0.113.7"]))
    await waitFor(() => expect(field("IPv4 address").value).toBe("203.0.113.7"))
    expect(document.activeElement).toBe(field("Comment"))
  })

  test("is offered, and does not take the place of one that was typed meanwhile", async () => {
    const { user, reply } = await slow()
    await user.type(field("IPv4 address"), "198.51.100.9")
    await reply(own(["203.0.113.7"]))
    const offer = await screen.findByRole("combobox", { name: "Address of vps-1" })
    expect([field("IPv4 address").value, offer.textContent, document.activeElement === field("IPv4 address")]).toEqual(["198.51.100.9", "Choose an address", true])
    await choose(user, "Address of vps-1", "203.0.113.7")
    expect(field("IPv4 address").value).toBe("203.0.113.7")
    expect(screen.queryByRole("combobox", { name: "Address of vps-1" })).toBeNull()
  })

  test("is offered too when the change is under review by then", async () => {
    const { hide, reply } = await slow()
    hide(true)
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    await reply(own(["203.0.113.7"]))
    hide(false)
    expect((await screen.findByRole("combobox", { name: "Address of vps-1" })).textContent).toBe("Choose an address")
    expect(field("IPv4 address").value).toBe("")
  })

  test.each<[StubResponse, string]>([
    [own(["2001:db8::7"]), "vps-1 has no public IPv4 address of its own. Type the address your provider shows."],
    [own(), "vps-1 runs an older Darkpanel that reports no addresses. Update it or type the address."],
    [own(null), "vps-1 could not read its addresses. Type the address."],
    [refusedWith(409, "module.unavailable", "module hostinfo is unavailable"), "Host information is off on vps-1. Type the address."],
    [refusedWith(504, "host.timeout", "the host did not answer"), "Reading the addresses of vps-1 failed. Type the address."],
  ])("is typed where it gives none: %#", async (reply, text) => {
    await ask(reply)
    expect((await screen.findByText(text)).getAttribute("role")).toBe("status")
    expect(field("IPv4 address").value).toBe("")
  })
})

test("characters that nobody sees are named under their field, and stay as they are", async () => {
  const ssh = recordOf("A", "ssh.example.com")
  const { user, calls, onReview } = show(ssh)
  expect(noteOf(field("Comment"))).toBe(String.raw`Holds characters that are not seen: \u202e`)
  await fill(user, "IPv4 address", "203.0.113.12")
  await send(user)
  await waitFor(() => expect(onReview).toHaveBeenCalledTimes(1))
  await user.type(field("Comment"), "!")
  await send(user)
  await waitFor(() => expect(onReview).toHaveBeenCalledTimes(2))
  const own = { zone: zone.id, record: ssh.id, name: ssh.name, content: "203.0.113.12" }
  expect(inputsOf(calls, UPDATE)).toEqual([own, { ...own, comment: "Ask Mia first\u202e!" }])
})
