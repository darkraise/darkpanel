/// <reference types="node" />
import { readFileSync } from "node:fs"
import { describe, expect, test } from "vitest"
import { ApiError } from "@/api/client"
import { inWords } from "@/lib/dns-refusal"
import { hiddenIn, visible } from "@/lib/visible"
import {
  answeredBy,
  ascii,
  beforeZone,
  changeText,
  dnssecText,
  findRecords,
  fullName,
  lockText,
  lockWords,
  namesIn,
  noticesOf,
  proxyText,
  rowItems,
  serverLines,
  serves,
  showText,
  ttlText,
  valueText,
  whyLocked,
  zoneState,
} from "./dns"
import * as fx from "./fixtures"
import type { DnsRecord, RecordLock, Zone } from "./types"

const zone = fx.domains.default.details.zone
const recordOf = (type: string, name: string) => fx.domains.default.list.records.find((r) => r.type === type && r.name === name)!

// The refusals of the controller, as its own tests write them.
const refusals = JSON.parse(readFileSync("../internal/modules/cloudflare/records/testdata/refusals.json", "utf8")) as { when: string; code: string; path: string; text: string }[]

describe("a domain", () => {
  test.each<[over: Partial<Zone>, status: string, label: string]>([
    [{}, "ok", "Active"],
    [{ paused: true }, "info", "Paused at Cloudflare"],
    [{ status: "pending" }, "warn", "Waiting for name servers"],
    [{ status: "pending", paused: true }, "warn", "Waiting for name servers"],
    [{ status: "initializing" }, "warn", "Not set up"],
    [{ status: "moved" }, "error", "Moved away"],
    [{ status: "read only" }, "off", "Read only"],
    [{ type: "partial" }, "ok", "Active"],
  ])("%o has a state in words", (over, status, label) => {
    expect(zoneState({ ...zone, ...over })).toEqual({ status, label })
  })

  test("is answered by Cloudflare or by others", () => {
    expect(["full", "partial", "secondary", "internal", "odd"].map((type) => answeredBy({ ...zone, type }))).toEqual([
      "Cloudflare",
      "Another provider",
      "A copy of another server",
      "Cloudflare, in private networks",
      "odd",
    ])
  })

  const servers = fx.domains.default.details.nameServers
  const said = (over: Partial<Zone>, nameServers = servers, total = 35) => noticesOf({ ...zone, ...over }, nameServers, total).map((n) => [n.variant, ...n.sentences])
  test("has a notice for whatever keeps its records from being changed", () => {
    const closed = (reason: string, over: Partial<Zone> = {}) => said({ ...over, reason, editable: false })
    expect(said({})).toEqual([])
    expect(closed("status", { status: "pending" })).toEqual([
      ["warning", "This domain does not use Cloudflare name servers yet; its records are shown only.", "Enter ada.ns.cloudflare.com and bob.ns.cloudflare.com at your registrar."],
    ])
    expect(said({ status: "pending", reason: "status", editable: false }, [])).toEqual([["warning", "This domain does not use Cloudflare name servers yet; its records are shown only."]])
    expect(closed("status", { status: "initializing" })).toEqual([["warning", "Cloudflare has not set this domain up yet; its records are shown only."]])
    expect(closed("status", { status: "moved" })).toEqual([["destructive", "Your registrar no longer points this domain to Cloudflare.", "These records are unused."]])
    expect(closed("status", { status: "read only" })).toEqual([["info", "This domain is not active at Cloudflare; its records are shown only."]])
    expect(closed("partial", { type: "partial" })).toEqual([["info", "Another provider answers for this domain.", "Change its records there."]])
    expect(closed("secondary", { type: "secondary" })).toEqual([["info", "This domain is copied from another server.", "Change its records there."]])
    expect(closed("internal", { type: "internal" })).toEqual([["info", "This domain answers in private networks only; its records are shown only."]])
    expect(said({ reason: "large", editable: false }, servers, 12400)).toEqual([["info", "This domain has 12,400 records.", "Darkpanel shows the first 5,000 and changes none."]])
    expect(closed("names")).toEqual([["warning", "Darkpanel cannot read which names it uses itself, so it changes no record now."]])
  })

  test("that is paused says so, beside what else there is to say, and not before it is active", () => {
    const paused = ["warning", "Paused at Cloudflare: all records answer as DNS only, so server addresses are public."]
    expect(said({ paused: true })).toEqual([paused])
    expect(said({ paused: true, reason: "names", editable: false }).map(([, first]) => first)).toEqual(["Darkpanel cannot read which names it uses itself, so it changes no record now.", paused[1]])
    expect(said({ paused: true, status: "pending", reason: "status", editable: false })).toHaveLength(1)
  })

  test("has a state of DNSSEC in words", () => {
    expect(["active", "pending", "pending-disabled", "disabled", "error", "unknown", "odd"].map(dnssecText)).toEqual([
      "On", "Waiting for your registrar", "Being turned off", "Off", "Error", "Unknown", "Unknown",
    ])
  })
})

describe("a record", () => {
  test("shows a text as it can be typed", () => {
    const dkim = `v=DKIM1; k=rsa; p=${"A".repeat(237)}`
    for (const [content, shown] of [
      [`"v=spf1 -all"`, "v=spf1 -all"],
      [`"a" "b"`, `"a" "b"`],
      [`"${dkim}" "BBBB"`, `${dkim}BBBB`],
      [`"${dkim.slice(1)}" "BBBB"`, `"${dkim.slice(1)}" "BBBB"`],
      [`"${dkim}" "${dkim}" "B"`, `${dkim}${dkim}B`],
      [`"${dkim}" "${dkim}" "B" "C"`, `"${dkim}" "${dkim}" "B" "C"`],
      [String.raw`"in\"si\\de"`, String.raw`in"si\de`],
      [String.raw`"\"quoted"`, String.raw`"\"quoted"`],
      [String.raw`"a\059b"`, "a;b"],
      [String.raw`"\195\188"`, String.raw`"\195\188"`],
      [`"b\u00fccher"`, `"b\u00fccher"`],
      [`""`, `""`],
      [`" a "`, " a "],
      ["no quotes", "no quotes"],
      [`"open`, `"open`],
      [String.raw`"cut\12`, String.raw`"cut\12`],
      ["", ""],
    ] as const) {
      expect(showText(content), content).toBe(shown)
    }
  })

  test("has its priority before its value", () => {
    expect(valueText(recordOf("SRV", "_sip._tls.example.com"))).toBe("100 1 443 sip.example.net")
    expect(valueText(recordOf("MX", "lists.example.com"))).toBe("10 mail.example.com")
    expect(valueText({ ...recordOf("MX", "lists.example.com"), priority: 0 })).toBe("0 mail.example.com")
    expect(valueText(recordOf("TXT", "_dmarc.example.com"))).toBe("v=DMARC1; p=quarantine; rua=mailto:dmarc@example.com")
    expect(valueText(recordOf("CAA", "example.com"))).toBe('0 issue "letsencrypt.org"')
  })

  test("shows the characters that nobody sees, and those that turn a text around", () => {
    expect(visible("a\u202eb\u200b\u00a0c\n\u{e0041}")).toBe(String.raw`a\u202eb\u200b\u00a0c\u000a\u{e0041}`)
    expect(visible("Bücherei – naïve 日本 🙂 e\u0301 $%")).toBe("Bücherei – naïve 日本 🙂 e\u0301 $%")
    expect([hiddenIn("a\u202eb\u202e\u200b"), hiddenIn("Bücherei")]).toEqual([[String.raw`\u202e`, String.raw`\u200b`], []])
  })

  test("says whether visitors pass the proxy", () => {
    const [proxied, beside] = fx.domains.default.list.records.filter((r) => r.name === "cdn.example.com")
    const paused = { ...zone, paused: true }
    expect([proxied!, beside!, recordOf("A", "mail.example.com"), recordOf("CNAME", "shop.example.com")].map((r) => proxyText(r, zone))).toEqual([
      "Proxied",
      "Proxied with another record",
      "DNS only",
      "Proxied with another record",
    ])
    const bare = { ...proxied!, throughProxy: false }
    expect([bare, { ...beside!, throughProxy: false }].map((r) => proxyText(r, paused))).toEqual(["DNS only while paused", "DNS only"])
    // Its address is no secret, whatever the record asks for.
    expect(["pending", "initializing", "moved", "read only"].map((status) => proxyText(bare, { ...paused, status }))).toEqual(Array.from({ length: 4 }, () => "Proxied once active"))
    expect([proxyText({ ...bare, hiddenBy: "sub.example.com" }, zone), proxyText(bare, zone)]).toEqual(["Not answered here", "DNS only"])
    // The others on a proxied name are answered beside the proxy.
    expect(fx.domains.default.list.records.filter((r) => proxyText(r, zone) === null).map((r) => r.type)).toEqual(
      fx.domains.default.list.records.map((r) => r.type).filter((t) => !["A", "AAAA", "CNAME"].includes(t)),
    )
  })

  test("is called by its value too where another one of its kind has the name", () => {
    const { records } = fx.domains.default.list
    const called = namesIn(records)
    expect(called(recordOf("A", "mail.example.com"))).toBe("mail.example.com")
    expect(records.filter((r) => ["lists.example.com", "cdn.example.com"].includes(r.name) || (r.name === "example.com" && ["TXT", "CAA"].includes(r.type))).map(called).sort()).toEqual([
      "cdn.example.com (203.0.113.21)",
      "cdn.example.com (203.0.113.22)",
      'example.com (0 iodef "mailto:security@example.com")',
      'example.com (0 issue "letsencrypt.org")',
      "example.com (google-site-verification=rXOx…9aKSWvsR1EbUSIQ)",
      "example.com (v=spf1 include:_spf.mx.cloudflare.net ~all)",
      "lists.example.com (10 mail.example.com)",
      "lists.example.com (30 relay.example.com)",
    ])
    const alike = ["dns", "http"].map((method, i) => ({ ...recordOf("CAA", "example.com"), id: String(i), content: `0 issue "letsencrypt.org; validationmethods=${method}-01"` }))
    expect(alike.map(namesIn(alike))).toEqual(['example.com (0 issue "letsencrypt.org; val…methods=dns-01")', 'example.com (0 issue "letsencrypt.org; val…ethods=http-01")'])
    const hidden = { ...recordOf("TXT", "_dmarc.example.com"), content: '"a\u202eb"' }
    expect(namesIn([hidden, { ...hidden, id: "2" }])(hidden)).toBe(String.raw`_dmarc.example.com ("a\u202eb")`)
  })

  test("has a TTL in the largest unit that it fills", () => {
    expect([1, 60, 90, 120, 300, 3600, 5400, 7200, 86400, 604800].map(ttlText)).toEqual([
      "Automatic", "1 minute", "90 seconds", "2 minutes", "5 minutes", "1 hour", "90 minutes", "2 hours", "1 day", "7 days",
    ])
  })
})

describe("the list", () => {
  const names = (filter: { text?: string; kind?: string }, records = fx.domains.default.list.records) => findRecords(records, zone, { text: "", kind: "", ...filter }).map((r) => r.name)

  test("begins with the domain itself, then the names by their part before it, and the kinds of a name together", () => {
    const sorted = names({})
    expect(sorted.length).toBe(fx.domains.default.list.records.length)
    expect(sorted.slice(0, 11)).toEqual([...Array.from({ length: 8 }, () => "example.com"), "*.dev.example.com", "_25._tcp.mail.example.com", "_dmarc.example.com"])
    const parts = sorted.map((n) => beforeZone(n, zone))
    expect(parts).toEqual([...parts].sort())
    expect(findRecords([...fx.domains.default.list.records].reverse(), zone, { text: "", kind: "" }).slice(0, 8).map((r) => r.type)).toEqual(["A", "AAAA", "CAA", "CAA", "MX", "MX", "TXT", "TXT"])
  })

  test("is found by name, value and comment, also by a name as it is typed in the form", () => {
    expect(names({ text: " SSH " })).toEqual(["ssh.example.com", "ssh.example.com"])
    expect(names({ text: "203.0.113.5" })).toEqual(["agents.example.com", "panel.example.com"])
    expect(names({ text: "second MAIL" })).toEqual(["relay.example.com"])
    expect(names({ text: "v=spf1 inc" })).toEqual(["example.com"])
    expect(names({ text: "10 mail" })).toEqual(["lists.example.com"])
    expect(names({ text: "bücher" })).toEqual(["xn--bcher-kva.example.com"])
    for (const text of ["Bücher.Example", "bücher.example.com.", "xn--bcher"]) expect(names({ text }), text).toEqual(["xn--bcher-kva.example.com"])
    expect(names({ text: "nowhere" })).toEqual([])
    expect(names({ text: "bü cher" })).toEqual([])
  })

  test("is narrowed to a kind", () => {
    expect(names({ kind: "NS" })).toEqual(["sub.example.com", "sub.example.com"])
    expect(names({ kind: "MX", text: "relay" })).toEqual(["lists.example.com"])
  })
})

describe("a name", () => {
  test("is the part before the domain, however much of the rest is typed", () => {
    for (const [typed, name] of [
      ["www", "www.example.com"],
      [" WWW ", "www.example.com"],
      ["", "example.com"],
      ["@", "example.com"],
      ["www.example.com", "www.example.com"],
      ["www.Example.com.", "www.example.com"],
      ["example.com", "example.com"],
      ["*", "*.example.com"],
      ["_sip._tls", "_sip._tls.example.com"],
      ["bücher", "xn--bcher-kva.example.com"],
      ["*.Bücher", "*.xn--bcher-kva.example.com"],
      ["a b", "a b.example.com"],
      ["notexample.com", "notexample.com.example.com"],
    ] as const) {
      expect(fullName(typed, zone), typed).toBe(name)
    }
    expect(fullName("www.bücher.example", { ...zone, name: "xn--bcher-kva.example" })).toBe("www.xn--bcher-kva.example")
    // Digits as an East Asian keyboard gives them are those digits, and no number of an address.
    expect(["１", "１０", "０ｘ７f", "ｗｗｗ。１"].map((typed) => fullName(typed, zone))).toEqual(["1.example.com", "10.example.com", "0x7f.example.com", "www.1.example.com"])
    expect([ascii("２０３.０.１１３.７"), ascii("１")]).toEqual(["203.0.113.7", "1"])
    // What is no name goes to the controller as it is, which refuses it.
    for (const typed of ["bü cher", "ü@www", "ü/www", "ü?www", "ü#www", "ü:80", "ü%77"]) expect(fullName(typed, zone), typed).toBe(`${typed}.example.com`)
  })

  test("is shown in its part before the domain and the domain", () => {
    expect([beforeZone("www.example.com", zone), beforeZone("example.com", zone), beforeZone("www.notexample.com", zone)]).toEqual(["www", "", "www.notexample.com"])
  })
})

describe("a lock", () => {
  // Every reason the controller gives a record that cannot be changed.
  const locks = refusals
    .filter((r) => r.code === "cloudflare.record_locked" && /(manages (this|the names)|tunnel host name|in use by)/.test(r.text))
    .map(({ text }): RecordLock => {
      const [, reason = text, pageTitle = "", page = ""] = /^(.*); managed on the page "(.+)" \((.+)\)$/.exec(text) ?? []
      return { scope: /, (and this change|which cannot)/.test(text) ? "value" : "all", reason, page, pageTitle }
    })

  test("says in a few words who keeps the record", () => {
    expect([...new Set(locks.map(lockWords))]).toEqual([
      "Managed by Cloudflare",
      "Tunnel host name",
      "In use by the panel",
      "In use by the agents of db-1 and vps-1",
      "Needed by a tunnel host name",
      "In use by the DERP server of vps-1",
    ])
    expect(lockWords(recordOf("A", "agents.example.com").lock!)).toBe("In use by the agents of db-1, vps-1, web-1 and 4 more")
  })

  test("says all that helps, and nothing of a change that nobody asked for", () => {
    expect(lockText(recordOf("A", "panel.example.com").lock!)).toBe("panel.example.com is in use by the panel; add the new address beside the old one first, then delete the old record")
    for (const lock of locks) expect(lockText(lock)).not.toContain("this change")
  })

  test("says why in one sentence", () => {
    expect([...new Set(locks.map(whyLocked))]).toEqual([
      "Email Routing manages this record",
      "Cloudflare manages this record",
      "Cloudflare manages the names at and below cf-bounce.example.com",
      "app.example.com is a tunnel host name",
      "panel.example.com is a tunnel host name",
      "panel.example.com is in use by the panel",
      "agents.example.com is in use by the agents of db-1 and vps-1",
      "app.sub.example.com is a tunnel host name",
      "derp.example.com is in use by the DERP server of vps-1, which cannot pass Cloudflare's proxy",
      "agents.example.com is in use by the agents of db-1 and vps-1, which cannot pass Cloudflare's proxy",
    ])
  })
})

describe("the menu of a record", () => {
  const menu = (r: DnsRecord, z = zone) => rowItems(r, z).map(({ label, reason, to }) => [label, ...(reason ?? to ? [reason ?? to] : [])])

  test("offers what the record allows, and says of the rest why not", () => {
    expect(menu(recordOf("A", "mail.example.com"))).toEqual([["Details"], ["Edit"], ["Delete"]])
    expect(menu(recordOf("LOC", "office.example.com"))).toEqual([["Details"], ["Delete"]])
    expect(menu(recordOf("AAAA", "api.example.com"))).toEqual([["Details"], ["Edit", "Managed by Cloudflare"], ["Delete", "Managed by Cloudflare"]])
    expect(menu(recordOf("CNAME", "app.example.com"))).toEqual([["Details"], ["Edit", "Tunnel host name"], ["Delete", "Tunnel host name"], ["Open Hostnames", "/cloudflare/hostnames"]])
    // Its TTL and its comment stay free.
    expect(menu(recordOf("A", "panel.example.com"))).toEqual([["Details"], ["Edit"], ["Delete", "In use by the panel"], ["Open Panel exposure", "/hosts/01JE00000000000000000000H1/panel"]])
  })

  test("only shows a record of a domain that cannot be changed", () => {
    for (const name of ["panel.example.com", "mail.example.com"]) expect(menu(recordOf("A", name), { ...zone, editable: false, reason: "names" })).toEqual([["Details"]])
    expect(menu(recordOf("A", "mail.example.com"), { ...zone, paused: true })).toEqual([["Details"], ["Edit"], ["Delete"]])
  })
})

test("a change that was made reads otherwise than one that was only wanted", () => {
  const [lost, deleted] = fx.domains.default.details.changes
  expect([changeText(deleted!), changeText(lost!)]).toEqual(["Deleted A record", "Add A record"])
  expect(["completed", "reverted", "applying", "failed", "interrupted", "undoing", "kept"].map((state) => changeText({ ...lost!, kind: "update", state }))).toEqual([
    "Changed A record", "Changed A record", "Change A record", "Change A record", "Change A record", "Change A record", "Change A record",
  ])
})

test("hosts whose Nginx Proxy Manager serves the name stand before those that were not asked", () => {
  expect(serverLines("blog.example.com", ["vps-1", "web-1"], ["db-1"])).toEqual([
    "Nginx Proxy Manager on vps-1 serves this name.",
    "Nginx Proxy Manager on web-1 serves this name.",
    "db-1 could not be asked whether it serves this name.",
  ])
  expect(serverLines("*.dev.example.com", ["vps-1"], ["db-1"])).toEqual([
    "Nginx Proxy Manager on vps-1 serves names below dev.example.com.",
    "db-1 could not be asked whether it serves names below dev.example.com.",
  ])
})

test("a wildcard stands for the names below it, at the host as in the domain", () => {
  const by = (name: string) => [["dev.example.com"], ["A.dev.example.com", "x.example.net"], ["*.dev.example.com"], ["*.example.com"], ["notdev.example.com"]].filter((d) => serves(d, name)).map((d) => d[0])
  expect(by("a.dev.example.com")).toEqual(["A.dev.example.com", "*.dev.example.com", "*.example.com"])
  expect(by("*.dev.example.com")).toEqual(["A.dev.example.com", "*.dev.example.com", "*.example.com"])
  expect(by("dev.example.com")).toEqual(["dev.example.com", "*.example.com"])
})

test("what the API says of Cloudflare's answers is put in words that help", () => {
  const told = (code: string) => (inWords(new ApiError(503, code, "Provider unavailable")) as Error).message
  expect(["cloud.auth_failed", "cloud.permission_missing", "cloud.rate_limited", "cloud.unavailable", "cloud.uncertain_outcome"].map(told)).toEqual([
    "Cloudflare rejected the stored token. Connect the account again.",
    "The stored token may not do this. It needs Zone Read and DNS: Edit for this domain.",
    "Cloudflare was asked too often. Try again in 5 minutes.",
    "Cloudflare did not answer. Try again.",
    "Cloudflare did not say whether it stored the change. Open the change to check.",
  ])
  const other = new ApiError(409, "cloud.conflict", "the record is gone; nothing is left to undo")
  const broken = new TypeError("x")
  expect([inWords(other), inWords(broken)]).toEqual([other, broken])
  expect(inWords(new ApiError(502, "cloud.auth_failed", "Provider rejected the credentials", [], 7))).toMatchObject({ status: 502, code: "cloud.auth_failed", retryAfterSeconds: 7 })
})
