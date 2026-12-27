import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import { FORM_KINDS, noAddressText, noticesOf, type NoAddress } from "../src/modules/cloudflare/dns/dns"
import * as fx from "../src/modules/cloudflare/dns/fixtures"
import { audit, inEveryView, load, picture } from "./board-walk"
import type { DnsState } from "./dns-fixtures"
import { choose, menuOf, ZONE } from "./dns-walk"
import { HOST_ID, LONG_HOST_ID, mockApi } from "./fixtures"
import { settle } from "./page-checks"
import { leave } from "./forms"

// The DNS pages themselves, in the shell and in real dialogs and menus, in every state of
// their state matrix. The boards draw the same states from the same parts, at the same
// sizes, but in frames. Each state is audited for sideways scroll, cut text and WCAG 2.1 AA,
// and saved as m14-dns-page-<state>-<width>-<theme>.png to BOARDS_DIR, or to the
// Playwright results.
test.describe.configure({ timeout: 240_000 })
test.use({ timezoneId: "UTC" })

const DOMAINS = "/cloudflare/dns"
const [ZONES, DETAILS, RECORDS] = ["cloudflare.zone.list/v1/read", "cloudflare.zone.get/v1/read", "cloudflare.record.list/v1/read"] as const
const [CREATE, UPDATE, DELETE] = ["cloudflare.record.create/v1", "cloudflare.record.update/v1", "cloudflare.record.delete/v1"] as const
const SUMMARY = "hostinfo/summary"

type Reply = { status?: number; json: unknown } | "hang"

const refusal = ({ code, message, fields = [] }: Partial<fx.Refusal> & { code: string }, status = 409): Reply => ({
  status,
  json: { type: "about:blank", title: "Refused", status, detail: message, code, errors: fields },
})
const silent = refusal({ code: "cloud.unavailable" }, 502)
const limited = refusal({ code: "cloud.rate_limited" }, 502)
const notConnected = refusal({ code: "cloud.not_connected" })

// answer gives the reply to the requests whose address ends with what, until the next
// answer to them or the next state of the domain.
async function answer(page: Page, what: string, reply: Reply) {
  await page.route(`**/api/v1/**/${what}`, (route) => (reply === "hang" ? undefined : route.fulfill(reply)))
}

const table = (page: Page) => page.getByRole("table", { name: "DNS records" })
const button = (page: Page, name: string | RegExp) => page.getByRole("button", { name })

// reread presses Refresh, which does nothing while the page still reads, and waits for
// what the page of a domain reads.
async function reread(page: Page) {
  const refresh = button(page, "Refresh")
  await expect(refresh).toHaveAttribute("aria-busy", "false")
  const answers = [RECORDS, DETAILS].map((read) => page.waitForResponse((r) => r.url().endsWith(read)))
  await refresh.click()
  await Promise.all(answers)
  await expect(refresh).toHaveAttribute("aria-busy", "false")
}

// become turns the domain on the page into another state.
async function become(page: Page, state: DnsState) {
  await mockApi(page, { signedIn: true, dns: state })
  await reread(page)
}

async function pick(page: Page, form: Locator, field: string, option: string) {
  await form.getByRole("combobox", { name: field }).click()
  await page.getByRole("option", { name: option, exact: true }).click()
  await expect(form.getByRole("combobox", { name: field })).toHaveText(option)
  // A list that closes takes the focus back once its animation has ended.
  await expect(page.locator("[role=listbox]")).toHaveCount(0)
}

async function escape(page: Page) {
  await leave(page)
  await expect(page.getByRole("dialog")).toHaveCount(0)
}

// walk makes a test of each viewport and theme in which shot audits and saves a state.
function walk(name: string, states: (page: Page, shot: (state: string) => Promise<void>) => Promise<void>) {
  inEveryView(`m14-dns page ${name}`, async (page, suffix) => {
    await page.clock.setFixedTime(fx.dnsNow)
    await mockApi(page, { signedIn: true, dns: true })
    await states(page, async (state) => {
      await settle(page)
      await audit(page)
      await page.screenshot({ path: picture(`m14-dns-page-${state}-${suffix}`), animations: "disabled" })
    })
  })
}

walk("domains", async (page, shot) => {
  const refresh = button(page, "Refresh")
  await answer(page, ZONES, "hang")
  await load(page, DOMAINS, page.getByRole("status", { name: "Loading domains" }))
  await shot("domains-loading")
  await answer(page, ZONES, silent)
  await load(page, DOMAINS, page.getByText("Couldn't load the domains: Cloudflare did not answer. Try again."))
  await shot("domains-error")
  await answer(page, ZONES, { json: { output: fx.zonesNone } })
  await button(page, "Retry").click()
  await expect(page.getByText("The token sees no domains")).toBeVisible()
  await shot("domains-none")
  await answer(page, ZONES, { json: { output: fx.zonesDefault } })
  await refresh.click()
  await expect(page.getByText("Waiting for name servers")).toBeVisible()
  await shot("domains-default")
  await answer(page, ZONES, { json: { output: fx.zonesWorst } })
  await refresh.click()
  await expect(page.getByRole("link", { name: "tenant-39.example.com" })).toBeVisible()
  await shot("domains-worst")
  await answer(page, ZONES, limited)
  await refresh.click()
  await expect(page.getByText("Couldn't load the domains: Cloudflare was asked too often.")).toBeVisible()
  await shot("domains-stale")
  await answer(page, ZONES, notConnected)
  await refresh.click()
  await expect(page.getByText("No Cloudflare account is connected")).toBeVisible()
  await shot("domains-not-connected")
})

const NOTICED = ["pending", "initializing", "moved", "inactive", "partial", "secondary", "internal", "paused", "names", "noQuota", "unread"] satisfies DnsState[]

walk("records", async (page, shot) => {
  await answer(page, RECORDS, "hang")
  await load(page, ZONE, page.getByRole("status", { name: "Loading records" }))
  await shot("records-loading")
  await answer(page, RECORDS, silent)
  await load(page, ZONE, page.getByText("Couldn't load the records: Cloudflare did not answer. Try again."))
  await shot("records-error")
  await answer(page, RECORDS, notConnected)
  await button(page, "Retry").click()
  await expect(page.getByText("No Cloudflare account is connected")).toBeVisible()
  await shot("records-not-connected")

  await mockApi(page, { signedIn: true, dns: true })
  await answer(page, DETAILS, silent)
  await load(page, ZONE, table(page))
  await expect(page.getByText("Couldn't load the facts of the domain: Cloudflare did not answer. Try again.")).toBeVisible()
  await expect(page.getByRole("group", { name: "About the domain" })).toContainText("Unknown")
  await shot("records-no-facts")
  await become(page, "default")
  await expect(button(page, "Recent changes")).toBeVisible()
  await shot("records-default")
  await answer(page, DETAILS, limited)
  await reread(page)
  await expect(page.getByText("Couldn't load the facts of the domain: Cloudflare was asked too often.")).toBeVisible()
  await shot("records-facts-stale")
  await button(page, "Recent changes").click()
  await expect(page.getByRole("dialog").getByText("Couldn't load the newest changes: Cloudflare was asked too often.")).toBeVisible()
  await shot("changes-stale")
  await escape(page)
  await become(page, "default")

  await menuOf(page, "A record panel.example.com").click()
  await expect(page.getByRole("menuitem", { name: "Open Panel exposure" })).toBeVisible()
  await shot("records-menu")
  await page.keyboard.press("Escape")
  await expect(page.getByRole("menu")).toHaveCount(0)
  await button(page, "Why the A record agents.example.com is locked").hover()
  await expect(page.getByRole("tooltip")).toContainText("agents.example.com is in use by the agents of")
  await shot("records-tip")
  await page.keyboard.press("Escape")

  const find = page.getByLabel("Find records")
  await find.fill("intranet")
  await expect(page.getByText("No record matches")).toBeVisible()
  await shot("records-no-match")
  await find.fill("www")
  for (const state of NOTICED) {
    await become(page, state)
    const { details, list } = fx.domains[state]
    const sentences = noticesOf(list.zone, details.nameServers, list.total).flatMap((notice) => notice.sentences)
    await expect(page.getByRole("main").getByRole("note").locator("p")).toHaveText(sentences)
    await shot(`records-${state}`)
  }
  await find.fill("tenant-0100")
  await become(page, "large")
  await expect(page.getByText("This domain has 12,400 records.")).toBeVisible()
  await shot("records-large")
  await find.fill("intranet")
  await expect(page.getByText("Only the first 5,000 records of this domain were searched.")).toBeVisible()
  await shot("records-no-match-large")
  await find.fill("")
  await become(page, "locked")
  await expect(button(page, "Why the A record derp.example.com is locked")).toBeVisible()
  await shot("records-locked")
  await become(page, "empty")
  await expect(page.getByText("No records yet")).toBeVisible()
  await shot("records-empty")
  await become(page, "worst")
  await expect(page.getByText("Showing 100 of 3500 records")).toBeVisible()
  await shot("records-worst")
  await answer(page, RECORDS, limited)
  await reread(page)
  await expect(page.getByText("Couldn't load the records: Cloudflare was asked too often.")).toBeVisible()
  await expect(page.getByText("Showing 100 of 3500 records"), "the old rows stay").toBeVisible()
  await shot("records-stale")
})

walk("form", async (page, shot) => {
  const form = page.getByRole("dialog", { name: "Add record" })
  const send = button(page, "Review change")
  await load(page, ZONE, table(page))
  await button(page, "Add record").click()
  for (const kind of FORM_KINDS) {
    await pick(page, form, "Type", kind)
    await shot(`form-${kind}`)
  }
  await pick(page, form, "Type", "CAA")
  await pick(page, form, "Applies to", "Reports of refused requests")
  await shot("form-CAA-report")

  await pick(page, form, "Type", "A")
  await form.getByLabel("Name", { exact: true }).fill("www")
  await form.getByLabel("IPv4 address").fill("203.0.113")
  await form.getByRole("checkbox", { name: "Send traffic through Cloudflare" }).click()
  await form.getByLabel("Comment").fill("Status page ".repeat(9))
  const wrong = [fx.refused.name, fx.refused.content, fx.refused.proxied, fx.refused.comment]
  await answer(page, `${CREATE}/plan`, refusal({ ...fx.refused.name, fields: wrong.flatMap((r) => r.fields) }, 400))
  await send.click()
  for (const { message } of wrong) await expect(form.getByText(message)).toBeVisible()
  await shot("form-errors")
  await answer(page, `${CREATE}/plan`, refusal(fx.refused.longest))
  await send.click()
  await expect(form.getByRole("alert").getByRole("link", { name: "Panel exposure" })).toBeVisible()
  await shot("form-refused")
  await escape(page)

  for (const [name, state] of [["agents.example.com", "in-use"], ["panel.example.com", "in-use-link"]] as const) {
    await choose(page, `A record ${name}`, "Edit")
    await expect(page.getByRole("dialog", { name: `Edit ${name}` }).getByRole("note")).toBeVisible()
    await shot(`form-${state}`)
    await escape(page)
  }
  await choose(page, "A record ssh.example.com", "Edit")
  await send.click()
  await expect(page.getByText("Nothing to change.")).toBeVisible()
  await shot("form-same")
  await escape(page)

  await answer(page, `${CREATE}/plan`, "hang")
  await button(page, "Add record").click()
  await form.getByLabel("IPv4 address").fill("203.0.113.7")
  await send.click()
  await expect(send).toHaveAttribute("aria-busy", "true")
  await shot("form-planning")
})

walk("host address", async (page, shot) => {
  const form = page.getByRole("dialog", { name: "Add record" })
  const ask = async () => {
    await form.getByRole("button", { name: "Use a host's address" }).click()
    await page.getByRole("menuitem", { name: "web-1" }).click()
  }
  await load(page, ZONE, table(page))
  await button(page, "Add record").click()
  await form.getByRole("button", { name: "Use a host's address" }).click()
  await expect(page.getByRole("menuitem", { name: "db-1: Offline" })).toBeVisible()
  await shot("address-menu")
  await answer(page, SUMMARY, "hang")
  await page.getByRole("menuitem", { name: "web-1" }).click()
  await expect(form.getByRole("button", { name: "Asking web-1" })).toBeVisible()
  await shot("address-asking")

  // Another kind of record forgets the question.
  await pick(page, form, "Type", "AAAA")
  await pick(page, form, "Type", "A")
  await answer(page, SUMMARY, { json: { publicAddresses: ["203.0.113.7", "203.0.113.8"] } })
  await ask()
  await expect(form.getByRole("combobox", { name: "Address of web-1" })).toHaveText("203.0.113.7")
  await shot("address-several")
  await form.getByLabel("IPv4 address").fill("198.51.100.9")
  await expect(form.getByRole("combobox", { name: "Address of web-1" })).toHaveText("Choose an address")
  await shot("address-typed")
  const replies: Record<NoAddress, Reply> = {
    none: { json: { publicAddresses: [] } },
    old: { json: {} },
    unread: { json: { publicAddresses: null } },
    off: refusal({ code: "module.unavailable" }),
    failed: refusal({ code: "host.offline" }, 503),
  }
  for (const [why, reply] of Object.entries(replies)) {
    await answer(page, SUMMARY, reply)
    await ask()
    await expect(form.getByRole("status")).toHaveText(noAddressText(why as NoAddress, "web-1", "A"))
    await shot(`address-${why}`)
  }
})

walk("details and recent changes", async (page, shot) => {
  const details = async (type: string, name: string, state: string) => {
    await choose(page, `${type} record ${name}`, "Details")
    await expect(page.getByRole("dialog", { name })).toBeVisible()
    await shot(`details-${state}`)
    await escape(page)
  }
  await load(page, ZONE, table(page))
  await details("LOC", "office.example.com", "loc")
  await details("NAPTR", "voice.example.com", "naptr")
  await details("TLSA", "_25._tcp.mail.example.com", "tlsa")
  await details("SRV", "_sip._tls.example.com", "srv")
  await details("A", "panel.example.com", "locked")
  await details("CNAME", "www.example.com", "made")
  await button(page, "Recent changes").click()
  await expect(page.getByRole("dialog", { name: "Recent changes" }).getByText("Needs repair")).toBeVisible()
  await shot("changes-default")
  await escape(page)

  await become(page, "many")
  await details("TXT", "tenant-0002.example.com", "text")
  await become(page, "empty")
  await button(page, "Recent changes").click()
  await expect(page.getByText("No changes made here yet")).toBeVisible()
  await shot("changes-empty")
})

walk("review", async (page, shot) => {
  const dialog = page.getByRole("dialog")
  const apply = button(page, /^(Apply|Delete)$/)
  const [mail, blog] = ["A record mail.example.com", "A record blog.example.com"]
  const refused = async (state: string) => {
    await expect(dialog.getByRole("alert").getByRole("link", { name: "Panel exposure" })).toBeVisible()
    await shot(state)
  }
  const add = async (name: string) => {
    await button(page, "Add record").click()
    await dialog.getByLabel("Name", { exact: true }).fill(name)
    await dialog.getByLabel("IPv4 address").fill("203.0.113.7")
    await button(page, "Review change").click()
    await apply.click()
  }
  // The host with the longest name and db-1 have Nginx Proxy Manager as well, and db-1
  // does not answer.
  const npm = { id: "npm", version: 1, enabled: true, available: true, reason: null, checkedAt: null }
  await mockApi(page, { signedIn: true, dns: true, worstCase: true, editHost: (h) => (h.id === LONG_HOST_ID || h.name === "db-1" ? { ...h, online: true, modules: [npm] } : h) })
  await page.route("**/actions/npm.proxyhost.list/v1/read", (route) =>
    [HOST_ID, LONG_HOST_ID].some((id) => route.request().url().includes(id))
      ? route.fallback()
      : route.fulfill({ status: 503, json: { type: "about:blank", title: "Unavailable", status: 503, detail: "", code: "host.offline" } }),
  )
  // The event stream says nothing until it tells of the end of a change.
  let stream!: Route
  await page.route("**/api/v1/events", (route) => void (stream = route))
  await load(page, ZONE, table(page))
  // Of a record that is not asked for again: whoever did would wait for this plan as well.
  await answer(page, `${DELETE}/plan`, "hang")
  await choose(page, "A record ssh.example.com", "Delete")
  await expect(dialog.getByLabel("Planning the change")).toBeVisible()
  await shot("review-planning")
  await escape(page)
  await answer(page, `${DELETE}/plan`, refusal(fx.refused.inUse))
  await choose(page, mail, "Delete")
  await refused("review-refused")
  await escape(page)

  await answer(page, `${DELETE}/plan`, { json: fx.plans.delete })
  await choose(page, blog, "Delete")
  await expect(dialog.getByText("Nginx Proxy Manager on web-1 serves this name.")).toBeVisible()
  await expect(dialog.getByText("db-1 could not be asked whether it serves this name.")).toBeVisible()
  await shot("review-delete")
  await answer(page, `${DELETE}/apply`, refusal(fx.refused.inUse))
  await apply.click()
  await refused("review-refused-apply")
  await escape(page)

  await answer(page, `${UPDATE}/plan`, { json: fx.crowdedPlan })
  await choose(page, "A record example.com", "Edit")
  await dialog.getByLabel("Comment").fill("Moved")
  await button(page, "Review change").click()
  await expect(dialog.getByRole("checkbox", { name: /^Override / })).toHaveCount(4)
  await expect(dialog.getByText(/serves this name\.$/)).toHaveCount(3)
  await shot("review-worst")
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog", { name: "Edit example.com" })).toBeVisible()
  await escape(page)

  await add("status")
  await expect(dialog.getByTestId("change-done")).toBeVisible()
  await shot("review-done")
  await escape(page)
  const lost = fx.domains.default.details.changes.find((c) => c.state === fx.ended.lost.state)!
  const ended = await page.evaluate(async (id) => (await fetch(`/api/v1/changes/${id}`)).json() as Promise<object>, lost.changeId)
  await answer(page, `${CREATE}/apply`, { json: ended })
  await add("vpn")
  await expect(dialog.getByText("Cloudflare did not say whether it stored the change. Open the change to check.")).toBeVisible()
  await shot("review-lost")
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog", { name: "Add record" })).toBeVisible()
  await escape(page)

  // Another change, whose dialog is closed while it runs.
  const later = { ...ended, id: "01MA9N5CG00000000000000099" }
  const running = { json: { ...later, state: "applying", error: null } }
  await answer(page, `changes/${later.id}`, running)
  await answer(page, `${CREATE}/apply`, running)
  await add("vpn")
  await expect(dialog.getByText("Writing the record at Cloudflare")).toBeVisible()
  await escape(page)
  await answer(page, `changes/${later.id}`, { json: later })
  await stream.fulfill({ contentType: "text/event-stream", body: `event: change\ndata: ${JSON.stringify({ changeId: later.id, action: "cloudflare.record.create", state: lost.state })}\n\n` })
  const toast = page.locator(".dr-toast", { hasText: "Failed: Add A record vpn.example.com" })
  await expect(toast).toContainText("Cloudflare did not say whether it stored the change. Open the change to check.")
  await expect(toast.getByRole("button", { name: "View change" })).toBeVisible()
  await expect(toast, "the whole toast is in sight").toBeInViewport({ ratio: 1 })
})
