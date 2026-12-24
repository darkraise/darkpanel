import { describe, expect, test } from "vitest"
import * as fx from "@/modules/monitors/fixtures"
import type { MonitorDetails } from "@/modules/monitors/types"
import words from "@/modules/monitors/words.json"
import { problems, schemaOf } from "./schema-check"

// unsaid are those of texts that are none of what the controller says, as words.json has it.
function unsaid(said: string[], texts: string[]): string[] {
  const parts: Record<string, string> = { "{name}": ".+", "{n}": "\\d+", "{time}": "\\d{4}-\\d\\d-\\d\\d \\d\\d:\\d\\d UTC", "{span}": "(\\d+ \\w+ ?)+" }
  const patterns = said.map((t) => new RegExp(`^${t.split(/(\{\w+\})/).map((p) => parts[p] ?? p.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("")}$`))
  return [...new Set(texts)].filter((text) => text !== "" && !patterns.some((p) => p.test(text)))
}

const answers = (action: string, value: unknown) => expect(problems(schemaOf(action, "output"), value)).toEqual([])

describe("the fixtures of the monitors", () => {
  test("every export is checked", () => {
    expect(Object.keys(fx).sort()).toEqual([
      "alerts", "checks", "eventsWorst", "formHosts", "historyOf", "lists", "manyHosts", "memberHosts", "monitorHosts", "monitorsNow", "noPlaces", "pages", "suggestions", "tests", "testsOf",
    ])
  })

  test("the hosts are what core.host.list answers", () => {
    for (const hosts of [fx.monitorHosts, fx.formHosts, fx.noPlaces, fx.manyHosts, fx.memberHosts("read"), fx.memberHosts("operate")]) answers("core.host.list", { hosts })
  })

  test.each(Object.entries(fx.lists))("the list %s is what monitors.monitor.list answers", (_, list) => answers("monitors.monitor.list", list))

  test.each(Object.entries(fx.checks))("the check %s is what monitors.monitor.check answers", (_, result) => answers("monitors.monitor.check", { results: [result] }))

  test.each(Object.entries({ ...fx.tests, several: fx.testsOf(["a", "b", "c"]) }))("the test %s is what monitors.monitor.test answers", (_, result) => answers("monitors.monitor.test", result))

  test.each(Object.entries(fx.suggestions))("the suggestions %s are what monitors.suggestion.list answers", (_, list) => answers("monitors.suggestion.list", list))

  test.each(Object.entries(fx.alerts))("the alerts %s are what monitors.alert.list answers", (_, list) => answers("monitors.alert.list", list))

  test.each(Object.entries(fx.pages))("the page %s is what its reads answer", (_, { details, events }) => {
    answers("monitors.monitor.get", details)
    answers("monitors.monitor.events", events)
    for (const range of ["24h", "7d", "30d", "90d"] as const) {
      const history = fx.historyOf(range, details.monitor)
      answers("monitors.monitor.history", history)
      expect(history.points.length).toBeLessThanOrEqual(720)
    }
  })

  test.each(Object.entries(fx.pages))("the days of the page %s hold no more than a day", (_, { details }: { details: MonitorDetails }) => {
    expect(details.days.length).toBeLessThanOrEqual(90)
    for (const { day, up, down, unmeasured, paused } of details.days) {
      expect(Math.min(up, down, unmeasured, paused), day).toBeGreaterThanOrEqual(0)
      expect(up + down + unmeasured + paused, day).toBeLessThanOrEqual(86_400)
    }
  })

  test("what is said of monitors and alerts is what the controller can say", () => {
    const [lists, pages, checks] = [Object.values(fx.lists), Object.values(fx.pages), Object.values(fx.checks)]
    const monitors = [...lists.flatMap((l) => l.monitors), ...pages.map((p) => p.details.monitor), ...checks.map((c) => c.monitor)]
    expect(
      unsaid(words.details, [
        ...monitors.flatMap((m) => [m.detail, m.last?.detail ?? "", ...(m.certificate?.faults ?? [])]),
        ...[...pages.flatMap((p) => p.events.events), ...fx.eventsWorst().events].map((e) => e.detail),
        ...lists.flatMap((l) => l.places).map((p) => p.detail),
        ...checks.map((c) => c.problem),
        ...Object.values(fx.tests).flatMap((t) => [t.problem, ...t.results.map((r) => r.detail)]),
      ]),
    ).toEqual([])
    const alerts = Object.values(fx.alerts).flatMap((a) => a.alerts)
    expect(unsaid(words.titles, alerts.map((a) => a.title))).toEqual([])
    expect(unsaid(words.alertDetails, alerts.map((a) => a.detail))).toEqual([])
  })

  test("the worst cases are as long as it gets", () => {
    const { monitors, places } = fx.lists.worst
    expect([monitors.length, places.filter((p) => p.problem !== "").length]).toEqual([500, 6])
    for (const { name, address } of [...monitors, fx.pages.worst.details.monitor]) expect([name.length, address.length]).toEqual([64, 2048])
    expect(fx.pages.worst.details.monitor.certificate!.faults).toHaveLength(3)
    const { suggestions, unreadable } = fx.suggestions.worst
    expect([suggestions.length, new Set(suggestions.map((s) => s.name)).size, unreadable.length]).toEqual([300, 300, 12])
    for (const { name } of suggestions) expect(name).toMatch(/^[A-Za-z0-9][A-Za-z0-9 ._-]{63}$/)
    expect(fx.alerts.worst.alerts).toHaveLength(200)
    for (const { detail, hostName } of fx.alerts.worst.alerts) expect([detail.length <= 90, hostName.length]).toEqual([true, 64])
    let read = 0
    for (let page = fx.eventsWorst(); ; page = fx.eventsWorst(page.next!)) {
      read += page.events.length
      if (page.next === null) break
    }
    expect(read).toBe(1000)
  })
})
