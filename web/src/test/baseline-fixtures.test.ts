/// <reference types="node" />
import { readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, test } from "vitest"
import type { Plan } from "@/api/types"
import * as fx from "@/modules/baseline-fixtures"
import type { Report, Row, Severity } from "@/modules/baseline/types"
import { problems, schemaOf, type Schema } from "./schema-check"

// The exports that are no whole answer: the time the others count from, and
// which hosts are offline, which another read tells.
const PARTS = ["baselineNow", "fleetOffline"]

const named = <T>(prefix: string) => Object.entries(fx).filter(([name]) => name.startsWith(prefix) && !PARTS.includes(name)) as [string, T][]
const reports = named<Report>("report")
const fleets = named<Row[]>("fleet")
const plans = Object.entries(fx).filter(([name]) => name.endsWith("Plan")) as [string, Plan][]
const made = reports.filter(([, { checkedAt }]) => checkedAt !== "")

const api = JSON.parse(readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../docs/api/openapi.json"), "utf8")) as { components: { schemas: { Plan: Schema } } }

// The severities the rules give the findings of a check.
const SEVERITIES: Record<Severity, string> = {
  critical: "ssh.root-password accounts.empty-password accounts.uid0 os.ended ports.no-login-service docker.api-tcp",
  high: "ssh.root-password ssh.password accounts.empty-password sudo.passwordless updates.security updates.automatic updates.reboot apt.unsigned apt.stale firewall.off ports.no-login-service ports.internal-service ports.unplanned docker.api-tcp docker.socket-mount docker.privileged files.root-runs-writable files.secret-modes files.setuid-unowned",
  medium: "ssh.password ssh.guessing ssh.weak-algorithms ssh.weak-keys ssh.risky-options accounts.weak-hash updates.security updates.automatic updates.reboot apt.stale packages.unsupported packages.vendor-behind firewall.off ports.internal-service ports.unplanned services.legacy apparmor.off time.unsynced net.forwarding kernel.aslr kernel.bpf kernel.links kernel.suid-dumps",
  low: "os.ended updates.security ports.internal-service files.root-runs-writable net.redirects net.rp-filter net.syncookies kernel.log kernel.ptrace kernel.pointers kernel.userns",
}

describe("the security check's fixtures", () => {
  test("every export is checked", () => {
    expect([...PARTS, ...[...reports, ...fleets, ...plans].map(([name]) => name)].sort()).toEqual(Object.keys(fx).sort())
  })

  test.each(reports)("%s is what baseline.report.get answers", (_, report) => {
    expect(problems(schemaOf("baseline.report.get", "output"), report)).toEqual([])
  })

  test.each(fleets)("%s is what baseline.report.list answers", (_, hosts) => {
    expect(problems(schemaOf("baseline.report.list", "output"), { hosts })).toEqual([])
  })

  test.each(plans)("%s is a plan about a finding of the default report", (_, plan) => {
    expect(problems(api.components.schemas.Plan, plan)).toEqual([])
    for (const { op, text } of plan.diff) expect([op, text]).toEqual([expect.stringMatching(/^[-+ ]$/), expect.stringMatching(/^\S/)])
    const [first, value] = plan.diff.map((l) => l.text)
    const [, title, severity] = /^Accept "(.+)" on web-1 \((.+)\)$/.exec(first!) ?? []
    const finding = fx.reportDefault.checks.flatMap((c) => c.findings).find((f) => f.title === title)
    expect([finding?.severity, `value: ${finding?.value}`]).toEqual([severity, value])
  })

  test("a report that was made holds each of the 43 checks once", () => {
    for (const [name, { checkedAt, checks }] of reports) expect(new Set(checks.map((c) => c.id)).size, name).toBe(checkedAt === "" ? 0 : 43)
  })

  test.each(made)("%s holds only what the rules of the controller answer", (_, { checks }) => {
    const of = (id: string) => checks.find((c) => c.id === id)!
    const outcome = (id: string) => of(id).outcome
    const passwords = [outcome("ssh.root-password"), outcome("ssh.password")]
    const signIn = passwords.includes("finding") ? "finding" : passwords.includes("unknown") ? "unknown" : "none"
    expect({ finding: ["finding", "passed"], unknown: ["unknown"], none: ["not_applicable"] }[signIn], "ssh.guessing").toContain(outcome("ssh.guessing"))
    const firewall = outcome("firewall.off")
    expect(outcome("ports.unplanned") === "not_applicable", "ports.unplanned").toBe(firewall === "finding")
    expect(outcome("net.redirects") === "not_applicable", "net.redirects").toBe(firewall === "finding" && of("firewall.off").findings[0]!.read.startsWith("ufw off"))
    const debian = of("os.ended").read.startsWith("Debian")
    expect(outcome("kernel.userns") === "not_applicable", "kernel.userns").toBe(debian)
    expect(outcome("packages.unsupported") === "not_applicable", "packages.unsupported").toBe(!debian)
    expect(of("kernel.pointers").read, "kernel.pointers").toMatch(debian ? /^kernel.kptr_restrict 0/ : /^kernel.kptr_restrict 1/)
    const docker = ["docker.api-tcp", "docker.socket-mount", "docker.privileged"].filter((id) => outcome(id) === "not_applicable")
    expect(docker, "docker").toHaveLength(docker.length === 0 ? 0 : 3)
    if (docker.length > 0) expect(checks.filter((c) => c.outcome === "passed" && /docker/i.test(c.read)).map((c) => c.id)).toEqual([])
    for (const { id, findings } of checks) for (const f of findings) expect(SEVERITIES[f.severity].split(" "), f.severity).toContain(id)
  })

  test.each(made)("%s saw nothing after it was made", (_, { checkedAt, checks }) => {
    const now = Date.parse(fx.baselineNow)
    expect(Date.parse(checkedAt)).toBeLessThanOrEqual(now)
    for (const { firstSeen, seenAt, unconfirmed, acceptance } of checks.flatMap((c) => c.findings)) {
      expect(Date.parse(firstSeen)).toBeLessThanOrEqual(Date.parse(seenAt))
      expect(seenAt === checkedAt, `${seenAt} ${checkedAt}`).toBe(!unconfirmed)
      expect(Date.parse(seenAt)).toBeLessThanOrEqual(Date.parse(checkedAt))
      if (acceptance === null) continue
      expect(acceptance.ended === "").toBe(acceptance.endedAt === "")
      expect(Date.parse(acceptance.at)).toBeLessThan(acceptance.ended === "" ? now : Date.parse(acceptance.endedAt))
    }
  })

  test("a finding is named once in its check, and at most 50 are listed", () => {
    for (const [name, { checks }] of reports) {
      for (const { id, findings, more } of checks) {
        expect(new Set(findings.map((f) => f.object)).size, `${name} ${id}`).toBe(findings.length)
        expect(more === null ? findings.length <= 50 : findings.length === 50, `${name} ${id}`).toBe(true)
      }
    }
  })

  // The limits the pages are built for and those of the host's answers, which no
  // schema names.
  test("the worst case is as long as it gets", () => {
    const { counts, checks } = fx.reportWorst
    const found = checks.flatMap((c) => c.findings)
    expect(found).toHaveLength(300)
    const longest = (text: (f: (typeof found)[number]) => string) => Math.max(...found.map((f) => text(f).length))
    expect(longest((f) => f.title)).toBe(90)
    expect(longest((f) => f.object.replace("file:", ""))).toBe(255)
    expect(longest((f) => f.value)).toBe(300)
    expect(longest((f) => f.acceptance?.reason ?? "")).toBe(500)
    expect(longest((f) => f.remedy.commands[0]!.text)).toBe(300)
    expect(checks.flatMap((c) => (c.more === null ? [] : [[c.findings.length + Object.values(c.more).reduce((a, b) => a + b, 0), c.reason]]))).toEqual([
      ...Array.from({ length: 4 }, () => [500, "The host has more than 500 accounts; the rest was not looked at."]),
      [200, "The host has more than 200 such files; the rest was not looked at."],
      [500, "The host has more than 500 such files; the rest was not looked at."],
    ])
    expect(Math.min(counts.critical, counts.high)).toBeGreaterThanOrEqual(1000)
    expect(fx.fleetWorst.map((h) => h.hostName.length)).toEqual(Array.from({ length: 200 }, () => 64))
  })

  test("below admin a report has no command and no place of a unit's program", () => {
    const told = (r: Report) => r.checks.flatMap((c) => c.findings)
    expect(told(fx.reportMember).flatMap((f) => f.remedy.commands)).toEqual([])
    expect(told(fx.reportDefault).flatMap((f) => f.remedy.commands)).not.toEqual([])
    const program = (r: Report) => told(r).find((f) => f.object.startsWith("unit:"))!.read
    expect([program(fx.reportDefault), program(fx.reportMember)]).toEqual(["path /opt/backup/run.sh; owner deploy; mode 0755", "owner deploy; mode 0755"])
  })
})
