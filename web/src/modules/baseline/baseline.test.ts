import { describe, expect, test } from "vitest"
import { formatClock, formatDay } from "@/lib/format"
import * as fx from "@/modules/baseline-fixtures"
import {
  aboutCheck,
  acceptedText,
  changesText,
  draftProblems,
  endedText,
  failureText,
  fleetCounts,
  headline,
  isOld,
  itemIn,
  itemsOf,
  itemSummary,
  itemTitle,
  lastDays,
  objectOf,
  openRows,
  pageName,
  unmadeText,
  worstHostsFirst,
  type Item,
} from "./baseline"
import type { Acceptance, Finding, Report, Row } from "./types"

const NOW = Date.parse(fx.baselineNow)
const HOUR = 3_600_000
const ago = (hours: number) => new Date(NOW - hours * HOUR).toISOString()

// change is report with its check id as over says.
const change = (report: Report, id: string, over: Partial<Report["checks"][number]>): Report => ({ ...report, checks: report.checks.map((c) => (c.id === id ? { ...c, ...over } : c)) })

describe("two reports", () => {
  const open = (n: number, of = fx.reportMany) => of.checks.find((c) => c.id === "files.setuid-unowned")!.findings.slice(0, n)
  const listed = (n: number, more: number) => change(fx.reportMany, "files.setuid-unowned", { findings: open(n), more: more === 0 ? null : { critical: 0, high: more, medium: 0, low: 0 } })

  test.each<[string, before: Report, after: Report, string]>([
    ["alike", fx.reportDefault, fx.reportDefault, "Nothing changed"],
    ["with everything repaired", fx.reportDefault, fx.reportClean, "10 fixed"],
    ["with one accepted meanwhile", fx.reportReopened, change(fx.reportReopened, "docker.privileged", { findings: fx.reportDefault.checks.find((c) => c.id === "docker.privileged")!.findings }), "Nothing changed"],
    ["with new findings", fx.reportClean, fx.reportReopened, "8 new findings"],
    // Two of those listed are gone, so two others moved up into the list.
    ["with more findings of a check than are listed", change(listed(50, 12), "files.setuid-unowned", { findings: [...open(48), { ...open(1)[0]!, object: "a" }, { ...open(1)[0]!, object: "b" }] }), listed(50, 10), "2 fixed"],
    ["whose list grew beyond its end", listed(49, 0), listed(50, 1), "2 new findings"],
  ])("%s", (_, before, after, said) => expect(changesText(before, after)).toBe(said))

  test("an item is found again until its row goes", () => {
    const [finding, unknown, partly] = [itemsOf(fx.reportDefault, "accepted")[0]!, itemsOf(fx.reportDefault, "unknown")[0]!, itemsOf(fx.reportReopened, "unknown")[0]!]
    expect([itemIn(fx.reportClean, finding), itemIn(fx.reportClean, unknown)?.check.outcome]).toEqual([undefined, "passed"])
    expect([itemIn(fx.reportReopened, partly)?.check.id, itemIn(change(fx.reportReopened, partly.check.id, { reason: "" }), partly)]).toEqual([partly.check.id, undefined])
  })
})

describe("headline", () => {
  test.each<[string, Report, status: string, label: string]>([
    ["the highest open severity", fx.reportDefault, "error", "1 critical"],
    ["all findings of a check, not only those listed", fx.reportMany, "warn", "62 high"],
    ["nothing open", fx.reportClean, "ok", "Nothing open"],
    ["nothing open, but checks unknown", fx.reportUnknown, "warn", "12 checks unknown"],
    ["an old report", fx.reportOld, "warn", "Old report"],
    ["an old report with nothing open", fx.reportOldClean, "warn", "Old report"],
    ["an old report with something severe", { ...fx.reportMany, checkedAt: ago(96) }, "warn", "62 high"],
    ["an old report with something critical", { ...fx.reportDefault, checkedAt: ago(96) }, "error", "1 critical"],
    ["no check yet", fx.reportNever, "off", "Not checked yet"],
    ["a first check that failed", fx.reportFirstFailed, "warn", "Check failed"],
    ["a revoked host that was never checked", fx.reportRevokedNever, "off", "Never checked"],
  ])("says %s", (_, report, status, label) => {
    expect(headline(report, NOW)).toMatchObject({ status, label })
  })

  test("is not green while a check is unknown in part, all its findings accepted", () => {
    const { findings } = itemsOf(fx.reportDefault, "accepted")[0]!.check
    const report = change(fx.reportClean, "docker.socket-mount", { outcome: "finding", findings, reason: "The host has more than 300 containers; the rest was not looked at." })
    expect(headline(report, NOW)).toMatchObject({ status: "warn", label: "1 check unknown" })
  })

  test("a report is old after 48 hours", () => {
    expect([isOld(ago(48), NOW), isOld(ago(48.01), NOW), isOld("", NOW)]).toEqual([false, true, false])
  })
})

describe("the rows of the tab", () => {
  const titles = (report: Report) => openRows(report).map((r) => ("finding" in r ? r.finding.title : `${r.more} more`))

  test("the worst findings come first, else in the order of the checks, and accepted ones not at all", () => {
    expect(titles(fx.reportDefault)).toEqual([
      "Redis (6379/tcp) is open to everybody",
      "2 accounts can sign in over SSH with a password",
      "No firewall closes this host's ports",
      "deploy can change a program that backup.service starts",
      "Nothing slows down password guessing",
      "12 security updates wait, the oldest for 3 days",
      "Automatic security updates do not run",
      "A restart has been due for 3 days",
      "eth0 accepts forged sender addresses",
      "Programs can read each other's memory",
    ])
  })

  test("how many more a check has stands after the last that is listed of it", () => {
    expect(titles(fx.reportMany).slice(-2)).toEqual(["/opt/legacy/bin/tool-50 starts as root and belongs to no package", "12 more"])
    // The next check is as severe.
    const rows = openRows(fx.reportWorst)
    expect(rows.slice(49, 52).map((r) => [r.check.id, "more" in r])).toEqual([["accounts.empty-password", false], ["accounts.empty-password", true], ["accounts.uid0", false]])
    // One of the fifty is accepted.
    expect(rows.filter((r) => r.check.id === "files.root-runs-writable").map((r) => "more" in r)).toEqual([...Array.from({ length: 49 }, () => false), true])
    const { findings } = fx.reportMany.checks.find((c) => c.more !== null)!
    const mixed = change(fx.reportMany, "files.setuid-unowned", { findings: [{ ...findings[0]!, title: "critical", severity: "critical" }, { ...findings[1]!, title: "high" }] })
    expect(titles(mixed)).toEqual(["critical", "high", "12 more"])
    // Accepted ones stand beside those that are listed, and may be less severe.
    const aside: Finding = { ...findings[2]!, severity: "low", acceptance: itemsOf(fx.reportDefault, "accepted")[0]!.finding!.acceptance }
    const beside = change(change(fx.reportMany, "files.setuid-unowned", { findings: [...findings, aside] }), "kernel.ptrace", { findings: [{ ...findings[3]!, title: "medium", severity: "medium" }] })
    expect(titles(beside).slice(-2)).toEqual(["12 more", "medium"])
  })

  test("a check with findings and a reason is among the unknown ones too", () => {
    expect(itemsOf(fx.reportReopened, "unknown").map((i) => [i.check.id, i.finding])).toEqual([["files.setuid-unowned", undefined]])
  })

  test("those that saw a part are told from those that saw nothing", () => {
    const none = itemsOf(fx.reportDefault, "unknown")
    const part = itemsOf(fx.reportReopened, "unknown")
    expect([none, [...none, ...none], part, [...part, ...part], [...none, ...part, ...part]].map(unmadeText)).toEqual([
      "1 check could not be made",
      "2 checks could not be made",
      "1 check could only be made in part",
      "2 checks could only be made in part",
      "1 check could not be made, 2 more only in part",
    ])
  })
})

test("what a row opens is headed by its finding, or by its check and what came of it", () => {
  const { checks } = fx.reportDefault
  const check = checks.find((c) => c.id === "ssh.password")!
  const finding = check.findings[0]!
  const head = (item: Item) => [itemTitle(item), itemSummary(item)]
  expect(head({ check, finding })).toEqual(["2 accounts can sign in over SSH with a password", `High, SSH, first seen ${formatDay(finding.firstSeen)}`])
  const outcomes = [...itemsOf(fx.reportDefault, "passed").slice(0, 1), ...itemsOf(fx.reportDefault, "unknown"), ...itemsOf(fx.reportReopened, "unknown"), ...itemsOf(fx.reportDefault, "not-applicable").slice(0, 1)]
  expect(outcomes.map(head)).toEqual([
    ["Root sign-in with a password", "Passed, SSH"],
    ["Programs that start as root", "Unknown, Files and services"],
    ["Programs that start as root", "Unknown in part, Files and services"],
    ["Open ports without a rule", "Does not apply, Firewall and ports"],
  ])
})

test("the check is explained with the time at which the host is due, if it is", () => {
  const { nextAt } = fx.reportDefault
  expect(aboutCheck(fx.reportDefault)).toBe(`Darkpanel reads settings, accounts, updates, ports and containers once a day, here at about ${formatClock(nextAt)}. It changes nothing.`)
  expect(aboutCheck(fx.reportNever)).toBe("Darkpanel reads settings, accounts, updates, ports and containers once a day. It changes nothing.")
})

describe("a failed check says why", () => {
  const failed = fx.reportFailed.failed!
  const offline = fx.reportOffline.failed!
  const told = (over: Partial<Report>, attempt = offline) => failureText({ ...fx.reportOffline, ...over }, attempt)

  test("and when the next one is made", () => {
    expect(told({}, failed)).toBe(`The host did not answer in time. The next try is at ${formatClock(failed.nextAt)}.`)
    for (const state of ["checked", "failed"] as const) expect(told({ state }), state).toBe("The host is offline. The next check starts as soon as it is connected.")
  })

  test("and no more on a host that is not checked again", () => {
    for (const state of ["revoked", "off", "old_agent", "pending"] as const) expect(told({ state }), state).toBe("The host is offline.")
  })

  test.each(["waiting", "running"] as const)("and no more while one is %s", (checking) => {
    expect([told({ checking }), told({ checking }, failed)]).toEqual(["The host is offline.", "The host did not answer in time."])
  })
})

test.each([
  ["", ""],
  ["port:tcp/6379", "port 6379/tcp"],
  ["port:tcp/rpc.statd", "port rpc.statd/tcp"],
  ["port:tcp/php/worker", "port php/worker/tcp"],
  ["file:/srv/a:b", "file /srv/a:b"],
  ["file:/srv/a\nb", "file /srv/a\nb"],
  ["unit:backup.service#1a2b3c4d", "unit backup.service"],
  ["unit:backup#1a2b3c4d#1a2b3c4d", "unit backup#1a2b3c4d"],
  ["file:/usr/local/bin/sudo#deadbeef", "file /usr/local/bin/sudo#deadbeef"],
  ["archive:Docker CE", "archive Docker CE"],
])("the object %j reads %j", (object, want) => {
  expect(objectOf(object)).toBe(want)
})

test.each([
  ["users", "Users and SSH"],
  ["fail2ban", "Intrusion prevention"],
  ["system", "System"],
  ["system/updates", "Updates"],
  ["system/packages", "Packages"],
  ["a-later-module", "a-later-module"],
])("the page %s is called %s", (page, name) => {
  expect(pageName(page)).toBe(name)
})

describe("acceptances", () => {
  const accepted = itemsOf(fx.reportDefault, "accepted")[0]!.finding!
  // The year is named also where it is this one, which other dates leave out.
  const [day, last] = ["03-01T12:00:00Z", "12-31"].map((rest) => `${new Date().getFullYear()}-${rest}`) as [string, string]
  const having = (over: Partial<Acceptance>): Finding => ({ ...accepted, acceptance: { ...accepted.acceptance!, at: day, ...over } })

  test("say who accepted a finding, when and until when", () => {
    expect([last, ""].map((until) => acceptedText(having({ until }).acceptance!))).toEqual([`By mia on ${formatDay(day, true)} until ${formatDay(last, true)}`, `By mia on ${formatDay(day, true)} without an end date`])
  })

  test("say why they ended", () => {
    const start = `The acceptance by mia ended on ${formatDay(day, true)}: `
    expect((["changed", "worse", "expired", "withdrawn"] as const).map((ended) => endedText(having({ ended, endedAt: day })))).toEqual([
      `${start}the value changed`,
      `${start}it became more severe`,
      `${start}its last day passed`,
      `${start}it was withdrawn`,
    ])
    expect([endedText(having({ ended: "" })), endedText({ ...accepted, acceptance: null })]).toEqual([null, null])
  })

  test("end between tomorrow and five years ahead, in UTC", () => {
    expect(lastDays(NOW)).toEqual({ first: "2026-12-23", last: "2031-12-22" })
    expect(lastDays(Date.parse("2026-12-31T23:59:59Z")).first).toBe("2027-01-01")
  })

  test.each([
    ["", undefined],
    ["2026-12-23", undefined],
    ["2031-12-22", undefined],
    ["2026-12-22", `Choose a day from ${formatDay("2026-12-23")} on`],
    ["2031-12-23", `Choose a day up to ${formatDay("2031-12-22")}`],
  ])("the last day %j is told %j", (until, problem) => {
    expect(draftProblems({ reason: "Behind the VPN", until }, NOW)).toEqual(problem === undefined ? {} : { until: problem })
  })

  test("take no day that is typed in part", () => {
    expect(draftProblems({ reason: "Behind the VPN", until: "", badDay: true }, NOW)).toEqual({ until: "Enter a whole date that exists, or leave it empty" })
  })

  test("need a reason", () => {
    expect(draftProblems({ reason: " \n", until: "" }, NOW)).toEqual({ reason: "Say why this is fine here" })
  })
})

describe("the hosts of the page Security", () => {
  test("those that are turned off or revoked count nowhere", () => {
    expect(fleetCounts(fx.fleetDefault)).toEqual({ grave: 3, unknown: 4, unchecked: 0 })
    expect(fleetCounts(fx.fleetUnchecked)).toEqual({ grave: 0, unknown: 0, unchecked: 6 })
  })

  test("the worst come first, then those nobody knows about, those with nothing open, and last those not checked any more", () => {
    const clean = fx.fleetDefault.find((h) => h.hostName === "api-1")!
    const named = (hostName: string, over: Partial<Row>): Row => ({ ...clean, hostName, ...over })
    const counts = (over: Partial<Row["counts"]>) => ({ counts: { ...clean.counts, ...over } })
    const hosts = [
      named("a-clean", {}),
      named("b-clean", {}),
      named("c-off", { state: "off", ...counts({ critical: 9 }) }),
      named("d-low", counts({ low: 9 })),
      named("e-old", { checkedAt: ago(96) }),
      named("f-failed", { state: "failed" }),
      named("g-high", counts({ high: 1 })),
      named("h-critical", counts({ critical: 1 })),
      named("i-unknown", counts({ unknown: 1 })),
      named("j-more-high", counts({ high: 2 })),
    ]
    expect(worstHostsFirst(hosts, NOW).map((h) => h.hostName)).toEqual(["h-critical", "j-more-high", "g-high", "d-low", "f-failed", "e-old", "i-unknown", "a-clean", "b-clean", "c-off"])
  })
})
