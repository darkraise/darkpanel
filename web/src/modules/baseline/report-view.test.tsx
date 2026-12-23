import { useState } from "react"
import { act, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { formatDay } from "@/lib/format"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import * as fx from "@/modules/baseline-fixtures"
import { expectNoAxeViolations, tabSequence } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import { aboutCheck, type Item, type ReportTab } from "./baseline"
import { ReportBody, ReportHeader, ReportLoading } from "./report-view"
import type { Report } from "./types"

const NOW = Date.parse(fx.baselineNow)
const MINUTE = 60_000

interface Shown {
  scope?: Scope
  tab?: ReportTab
  now?: number
  asking?: boolean
}

function show(report: Report, { scope = "admin", tab = "open", now = NOW, asking }: Shown = {}) {
  const onOpen = vi.fn<(item: Item) => void>()
  const onCheck = vi.fn()
  let read: (report: Report) => void = () => undefined
  function Page() {
    const [shown, setShown] = useState(tab)
    const [current, setCurrent] = useState(report)
    read = setCurrent
    return (
      <>
        <ReportHeader report={current} now={now} asking={asking} onCheck={onCheck} />
        <ReportBody report={current} now={now} tab={shown} onTab={setShown} onOpen={onOpen} />
      </>
    )
  }
  const page = renderWithProviders(<Page />, { hostScope: scope })
  // next is the answer of a later read.
  return { ...page, onOpen, onCheck, next: (r: Report) => act(() => read(r)) }
}

// pills are the pills in el, each with the status that colours it.
const pills = (el: Element) => [...el.querySelectorAll<HTMLElement>("[data-status]")].map((p) => [p.textContent, p.dataset.status])
const header = () => screen.getByRole("heading", { level: 2 }).parentElement!
const empty = () => screen.getByRole("heading", { level: 3 }).parentElement!
const iconOf = (el: Element) => el.querySelector("svg")!.getAttribute("class")
const tabs = () => screen.getAllByRole("tab").map((t) => t.textContent)
const table = (name: string) => screen.getByRole<HTMLTableElement>("table", { name })
const cells = (name: string) => [...table(name).rows].map((r) => [...r.cells].map((c) => c.textContent))

describe("the tab", () => {
  test("counts what is open and lists it with its severity, group and first day", async () => {
    const { container } = show(fx.reportDefault)
    expect(pills(header())).toEqual([["1 critical", "error"]])
    expect(
      [
        ["Critical: 1", "octagon-alert"],
        ["High: 3", "triangle-alert"],
        ["Medium: 4", "circle-alert"],
        ["Low: 2", "info"],
      ].map(([name, icon]) => iconOf(screen.getByRole("group", { name }))?.includes(`lucide-${icon}`)),
    ).toEqual([true, true, true, true])
    expect(screen.getByRole("tablist", { name: "Results" })).toBeTruthy()
    expect(tabs()).toEqual(["Open (10)", "Accepted (2)", "Unknown (1)", "Passed (27)", "Not applicable (3)"])
    const rows = cells("Open findings")
    expect(rows).toHaveLength(11)
    expect(rows[0]).toEqual(["Finding", "Severity", "Group", "First seen"])
    expect(rows[1]).toEqual(["Redis (6379/tcp) is open to everybody", "Critical", "Firewall and ports", formatDay("2026-12-20T13:22:00Z")])
    const severities = pills(table("Open findings"))
    expect(severities.filter(([label], i) => severities.findIndex((s) => s[0] === label) === i)).toEqual([["Critical", "error"], ["High", "warn"], ["Medium", "info"], ["Low", "off"]])
    expect(screen.getByText("1 check could not be made")).toBeTruthy()
    await expectNoAxeViolations(container)
  })

  test("the chosen tab takes the focus of a dialog whose row has gone", async () => {
    show(fx.reportDefault)
    await userEvent.setup().click(screen.getByRole("tab", { name: "Accepted (2)" }))
    expect([...document.querySelectorAll(`[${FALLBACK_FOCUS}]`)].map((e) => e.textContent)).toEqual(["Accepted (2)"])
  })

  test("each title is a button that opens its finding or check", async () => {
    const { onOpen } = show(fx.reportDefault)
    const user = userEvent.setup()
    await user.click(screen.getByRole("button", { name: "eth0 accepts forged sender addresses" }))
    await user.click(screen.getByRole("tab", { name: "Accepted (2)" }))
    expect(cells("Accepted findings")).toEqual([
      ["Finding", "Until", "By"],
      ["Container traefik can control Docker", formatDay("2027-01-31", true), "mia"],
      ["Container wireguard has the rights of the host", "No end date", "mia"],
    ])
    await user.click(screen.getByRole("button", { name: "Container traefik can control Docker" }))
    await user.click(screen.getByRole("tab", { name: "Unknown (1)" }))
    expect(cells("Checks")).toEqual([["Check", "Group"], ["Programs that start as root", "Files and services"]])
    await user.click(screen.getByRole("button", { name: "Programs that start as root" }))
    expect(onOpen.mock.calls.map(([{ check, finding }]) => [check.id, finding?.object])).toEqual([["net.rp-filter", "interface:eth0"], ["docker.socket-mount", "compose:proxy/traefik"], ["files.setuid-unowned", undefined]])
  })

  test("the last day of an acceptance has its year, also when that is this one", () => {
    const { checks } = fx.reportDefault
    const until = `${new Date().getFullYear()}-12-31`
    const over = checks.map((c) => ({ ...c, findings: c.findings.map((f) => ({ ...f, acceptance: f.acceptance && { ...f.acceptance, until } })) }))
    show({ ...fx.reportDefault, checks: over }, { tab: "accepted" })
    expect(cells("Accepted findings")[1]?.[1]).toBe(formatDay(until, true))
  })

  test("the keyboard goes from the chosen tab straight to the first title", async () => {
    show(fx.reportDefault)
    const user = userEvent.setup()
    await user.click(screen.getByRole("tab", { name: "Open (10)" }))
    expect(await tabSequence(user, 2)).toEqual(["Redis (6379/tcp) is open to everybody", "2 accounts can sign in over SSH with a password"])
  })

  // Where the table stands as cards, this label is all that names a value.
  test.each<[ReportTab, name: string]>([
    ["open", "Open findings"],
    ["accepted", "Accepted findings"],
    ["passed", "Checks"],
  ])("under %s each value carries the name of its column", (tab, name) => {
    show(fx.reportDefault, { tab })
    const [head, ...rows] = [...table(name).rows]
    const columns = [...head!.cells].slice(1).map((c) => c.textContent)
    for (const r of rows) expect([...r.cells].slice(1).map((c) => c.dataset.label)).toEqual(columns)
  })

  test("says after the fiftieth of a check how many more there are, in a row that opens nothing", () => {
    show(fx.reportMany)
    expect(tabs()[0]).toBe("Open (62)")
    const rows = within(table("Open findings")).getAllByRole("row")
    expect(rows).toHaveLength(52)
    expect(rows[51]!.textContent).toBe("and 12 more of this kind")
    expect(within(rows[51]!).queryByRole("button")).toBeNull()
  })

  test("names the check of those that are not listed once all others were accepted, and puts them among their like", () => {
    const { acceptance } = fx.reportDefault.checks.find((c) => c.id === "docker.privileged")!.findings[0]!
    const { counts, checks } = fx.reportDefault
    const many = fx.reportMany.checks.find((c) => c.id === "files.setuid-unowned")!
    const all = { ...many, findings: many.findings.map((f) => ({ ...f, acceptance })) }
    show({ ...fx.reportDefault, counts: { ...counts, high: 15, accepted: 52 }, checks: checks.map((c) => (c.id === all.id ? all : c)) })
    const rows = [...table("Open findings").rows].map((r) => r.cells[0]!.textContent)
    // After the last high finding, and before the first medium one.
    expect(rows.slice(4, 7)).toEqual(["deploy can change a program that backup.service starts", "12 more: Programs that start as root", "Nothing slows down password guessing"])
  })

  test("marks what the last check could not confirm", () => {
    show(fx.reportUnconfirmed)
    const marked = [...table("Open findings").rows].filter((r) => pills(r).some(([label, status]) => label === "Not confirmed" && status === "warn"))
    expect(marked.map((r) => r.cells[0]!.textContent)).toEqual([
      "Redis (6379/tcp) is open to everybody",
      "2 accounts can sign in over SSH with a password",
      "No firewall closes this host's ports",
      "Nothing slows down password guessing",
    ])
    expect(screen.getByText("9 checks could not be made")).toBeTruthy()
  })

  test("says of checks that saw a part that they were made in part", () => {
    show(fx.reportWorst)
    expect(screen.getByText("6 checks could only be made in part")).toBeTruthy()
  })

  test.each<[ReportTab, string]>([
    ["accepted", "No accepted findings."],
    ["unknown", "Every check could be made."],
    ["passed", "No check passed."],
    ["not-applicable", "Every check applies here."],
  ])("without anything under %s says so", (tab, text) => {
    show({ ...fx.reportClean, checks: [] }, { tab })
    expect(screen.getByRole("tabpanel").textContent).toBe(text)
  })
})

describe("with nothing open", () => {
  test("says so, and how many checks passed", () => {
    show(fx.reportClean)
    expect([pills(header()), empty().textContent]).toEqual([[["Nothing open", "ok"]], "Nothing open38 checks passed. 5 do not apply here."])
    expect(iconOf(empty())).toContain("lucide-circle-check")
  })

  test("counts one check as one, and none not at all", () => {
    const { counts } = fx.reportClean
    const { unmount } = show({ ...fx.reportClean, counts: { ...counts, passed: 1, notApplicable: 1 } })
    expect(screen.getByText("1 check passed. 1 does not apply here.")).toBeTruthy()
    unmount()
    show({ ...fx.reportClean, counts: { ...counts, passed: 43, notApplicable: 0 } })
    expect(screen.getByText("43 checks passed.")).toBeTruthy()
  })

  test.each<[string, Report, pill: string, icon: string, title: string, text: string, button: string | null]>([
    ["checks are unknown", fx.reportUnknown, "12 checks unknown", "circle-question-mark", "Nothing open, 12 checks unknown", "Nobody knows whether they would pass.", "Show them"],
    ["a check saw only a part", fx.reportPartly, "1 check unknown", "circle-question-mark", "Nothing open, 1 check unknown", "There may be more to find.", "Show it"],
    ["the report is old", fx.reportOldClean, "Old report", "clock", "Nothing was open 4 d ago", "That is too long ago to say how the host stands now.", null],
    ["the report is old and checks are unknown", fx.reportOldUnknown, "Old report", "clock", "Nothing was open 4 d ago, 12 checks unknown", "That is too long ago to say how the host stands now.", "Show them"],
  ])("does not leave it at that while %s", (_, report, pill, icon, title, text, button) => {
    show(report)
    expect(pills(header())).toEqual([[pill, "warn"]])
    expect(iconOf(empty())).toContain(`lucide-${icon}`)
    expect(empty().textContent).toBe(`${title}${text}${button ?? ""}`)
    expect(screen.queryByText("Nothing open")).toBeNull()
  })

  test("does not leave it at that once 48 hours have passed", () => {
    show(fx.reportClean, { now: NOW + 45 * 60 * MINUTE + MINUTE })
    expect([pills(header()), empty().textContent]).toEqual([[["Old report", "warn"]], "Nothing was open 2 d agoThat is too long ago to say how the host stands now."])
  })

  test("of one unknown check speaks as of one", () => {
    const { checks } = fx.reportUnknown
    show({ ...fx.reportUnknown, checks: checks.map((c) => (c.id === "firewall.off" || c.outcome !== "unknown" ? c : { ...c, outcome: "passed" })) })
    expect(empty().textContent).toBe("Nothing open, 1 check unknownNobody knows whether it would pass.Show it")
  })

  test("leads to the unknown checks and takes the focus along", async () => {
    show(fx.reportUnknown)
    await userEvent.setup().click(screen.getByRole("button", { name: "Show them" }))
    const tab = screen.getByRole("tab", { name: "Unknown (12)" })
    expect([tab.getAttribute("aria-selected"), document.activeElement]).toEqual(["true", tab])
    expect(cells("Checks")).toHaveLength(13)
  })
})

describe("Check now", () => {
  const button = () => screen.queryByRole("button", { name: "Check now" })

  test("is for operators", async () => {
    const { onCheck } = show(fx.reportDefault, { scope: "operate" })
    await userEvent.setup().click(button()!)
    expect(onCheck).toHaveBeenCalledOnce()
  })

  test.each<[string, Report, Scope]>([
    ["a viewer has none", fx.reportMember, "read"],
    ["a revoked host has none", fx.reportRevoked, "admin"],
  ])("%s", (_, report, scope) => {
    show(report, { scope })
    expect(button()).toBeNull()
  })

  test.each<[string, Report, Shown, said: string]>([
    ["is on its way", fx.reportDefault, { asking: true }, "1 criticalChecked 3 h ago"],
    ["waits", fx.reportWaiting, {}, "1 mediumWaiting for other hosts"],
    ["runs", fx.reportRunning, {}, "1 mediumChecking, up to 4 min"],
  ])("a check that %s is said and cannot be asked for again", async (_, report, shown, said) => {
    const { onCheck } = show(report, shown)
    expect(header().textContent).toBe(`Security check${said}Check now`)
    await userEvent.setup().click(button()!)
    expect([button()!.getAttribute("aria-busy"), document.activeElement, onCheck.mock.calls]).toEqual(["true", button(), []])
  })
})

describe("what is read out", () => {
  // live are the regions a screen reader reads again when they change.
  const live = () => [...document.querySelectorAll("[role=status], [role=alert], [aria-live]")]

  test("follows a check from its start to its failure, in one place", () => {
    const { next } = show(fx.reportFailed)
    const [region] = live()
    const said = [fx.reportWaiting, fx.reportRunning, fx.reportRetrying, fx.reportFailed, fx.reportDefault].map((report) => {
      next(report)
      return region!.textContent
    })
    expect(said).toEqual(["Waiting for other hosts", "Checking, up to 4 min", "Checking, up to 4 min", "The last check failed", ""])
    // The notice below says it to those who see it.
    next(fx.reportFailed)
    expect(region!.firstElementChild?.className).toBe("sr-only")
    expect(live()).toEqual([region])
  })

  test.each([
    ["a check", fx.reportDefault],
    ["a failed one", fx.reportFailed],
    ["a first one that failed", fx.reportFirstFailed],
    ["the last one of a revoked host", fx.reportRevoked],
    ["an old one", fx.reportOldClean],
  ])("is not the time that passes since %s", (_, report) => {
    const said = [0, 24 * 60].map((minutes) => {
      const { unmount } = show(report, { now: NOW + minutes * MINUTE })
      const texts = live().map((l) => l.textContent)
      unmount()
      return texts
    })
    expect(said[1]).toEqual(said[0])
  })
})

test("the check explains itself, on a revoked host it does not", async () => {
  const about = () => screen.queryByRole("button", { name: "About the security check" })
  const { unmount } = show(fx.reportDefault)
  await userEvent.setup().click(about()!)
  expect(screen.getAllByText(aboutCheck(fx.reportDefault)).length).toBeGreaterThan(0)
  unmount()
  show(fx.reportRevoked)
  expect(about()).toBeNull()
})

test("while the first read is on its way there is a named place for it, and no button", () => {
  renderWithProviders(
    <>
      <ReportHeader onCheck={vi.fn()} />
      <ReportLoading />
    </>,
  )
  const tiles = screen.getByRole("status", { name: "Loading the security check" })
  expect([tiles.childElementCount, tiles.nextElementSibling?.childElementCount]).toEqual([4, 3])
  expect([header().textContent, screen.queryByRole("button")]).toEqual(["Security check", null])
})

describe("without a fresh report", () => {
  test.each<[string, Report, pill: [string, string], icon: string, text: RegExp]>([
    ["never checked", fx.reportNever, ["Not checked yet", "off"], "clock", /^Not checked yetThe first check starts as soon as the host is connected\.$/],
    ["the first check runs", fx.reportFirstRunning, ["Not checked yet", "off"], "clock", /^Not checked yet$/],
    ["the first check failed", fx.reportFirstFailed, ["Check failed", "warn"], "triangle-alert", /^The first check failedThe host did not answer in time\. The next try is at \d\d:\d\d\.$/],
    ["the first check found the host offline", fx.reportFirstOffline, ["Check failed", "warn"], "triangle-alert", /^The first check failedThe host is offline\. The next check starts as soon as it is connected\.$/],
    ["a check runs after the first one failed", fx.reportFirstRetrying, ["Check failed", "warn"], "triangle-alert", /^The first check failedThe host did not answer in time\.$/],
    ["revoked before the first check", fx.reportRevokedNever, ["Never checked", "off"], "ban", /^Never checkedThis host is revoked\. It is not checked any more\.$/],
  ])("%s", (_, report, pill, icon, text) => {
    show(report)
    expect(pills(header())).toEqual([pill])
    expect(header().textContent).not.toContain("Checked")
    expect(iconOf(empty())).toContain(`lucide-${icon}`)
    expect(empty().textContent).toMatch(text)
    expect(screen.queryByRole("tab")).toBeNull()
  })

  test.each<[string, Report, RegExp]>([
    ["a failed check", fx.reportFailed, /^The last check failed 2 min ago: The host did not answer in time\. The next try is at \d\d:\d\d\.$/],
    ["an offline host", fx.reportOffline, /^The last check failed 2 min ago: The host is offline\. The next check starts as soon as it is connected\.$/],
    ["a check that runs after a failed one", fx.reportRetrying, /^The last check failed 1 h ago: The host did not answer in time\.$/],
    ["a revoked host", fx.reportRevoked, /^This host is revoked\. It is not checked any more\.$/],
  ])("%s keeps the last report under a notice", (_, report, notice) => {
    show(report)
    expect(screen.getByText(notice).closest<HTMLElement>("[data-variant]")!.dataset.variant).toBe(report.failed === null ? "default" : "warning")
    expect(cells("Open findings")).toHaveLength(3)
  })
})
