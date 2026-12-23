import { describe, expect, test } from "vitest"
import * as fx from "@/modules/monitors/fixtures"
import type { MonitorDetails } from "@/modules/monitors/types"
import { problems, schemaOf } from "./schema-check"

const answers = (action: string, value: unknown) => expect(problems(schemaOf(action, "output"), value)).toEqual([])

describe("the fixtures of the monitors", () => {
  test("every export is checked", () => {
    expect(Object.keys(fx).sort()).toEqual(["checks", "eventsWorst", "historyOf", "lists", "memberHosts", "monitorHosts", "monitorsNow", "pages"])
  })

  test("the hosts are what core.host.list answers", () => {
    for (const hosts of [fx.monitorHosts, fx.memberHosts("read"), fx.memberHosts("operate")]) answers("core.host.list", { hosts })
  })

  test.each(Object.entries(fx.lists))("the list %s is what monitors.monitor.list answers", (_, list) => answers("monitors.monitor.list", list))

  test.each(Object.entries(fx.checks))("the check %s is what monitors.monitor.check answers", (_, result) => answers("monitors.monitor.check", { results: [result] }))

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

  test("the worst cases are as long as it gets", () => {
    const { monitors, places } = fx.lists.worst
    expect([monitors.length, places.filter((p) => p.problem !== "").length]).toEqual([500, 6])
    for (const { name, address } of [...monitors, fx.pages.worst.details.monitor]) expect([name.length, address.length]).toEqual([64, 2048])
    expect(fx.pages.worst.details.monitor.certificate!.faults).toHaveLength(3)
    let read = 0
    for (let page = fx.eventsWorst(); ; page = fx.eventsWorst(page.next!)) {
      read += page.events.length
      if (page.next === null) break
    }
    expect(read).toBe(1000)
  })
})
