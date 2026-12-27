import { describe, expect, test } from "vitest"
import { fromCron, scheduleProblem, scheduleText } from "./schedule"

describe("fromCron", () => {
  test.each([
    ["0 2 * * *", "*-*-* 02:00:00"],
    ["30 4 * * 1", "Mon *-*-* 04:30:00"],
    ["0 9 * * 1-5", "Mon..Fri *-*-* 09:00:00"],
    ["0 9 * * mon,wed", "Mon,Wed *-*-* 09:00:00"],
    ["15 0 * * 0", "Sun *-*-* 00:15:00"],
    ["15 0 * * 5-7", "Fri..Sun *-*-* 00:15:00"],
    ["0 0 * * 0-6", "*-*-* 00:00:00"],
    ["* * * * *", "*-*-* *:*:00"],
    ["*/15 * * * *", "*-*-* *:00/15:00"],
    ["*/7 8-10 * * *", "*-*-* 08,09,10:00/7:00"],
    ["5,20,59 */6 1 jan,7 *", "*-01,07-01 00/6:05,20,59:00"],
    ["0 0 1 */3 *", "*-01/3-01 00:00:00"],
    ["  0   2 * * * ", "*-*-* 02:00:00"],
    ["@daily", "daily"],
    ["@weekly", "Sun *-*-* 00:00:00"],
  ])("reads %s as %s", (cron, calendar) => {
    expect(fromCron(cron)).toEqual({ calendar })
  })

  test.each(["60 * * * *", "0 24 * * *", "0 0 0 * *", "0 0 * 13 *", "0 0 * * 8", "0 0 13 * 5", "0 0 */2 * 1", "5/10 * * * *", "0 5-2 * * *", "0 0 L * *", "a b c d e", "@reboot"])("has no equal for %s", (cron) => {
    expect(fromCron(cron)).toEqual({ calendar: null })
  })

  test.each(["", "02:30", "hourly", "Mon *-*-* 04:00:00 UTC", "every day", "0 2 * * * /usr/bin/true"])("leaves %s to systemd", (text) => {
    expect(fromCron(text)).toBeNull()
  })
})

test("a refusal by systemd names the forms that it takes, any other stays", () => {
  expect(scheduleProblem("Failed to parse calendar specification 'every day': Invalid argument")).toContain("02:30")
  expect(scheduleProblem("This schedule never runs")).toBe("This schedule never runs")
})

test.each([
  ["daily", "Every day at 00:00"],
  ["*-*-* 02:30:00", "Every day at 02:30"],
  ["2:30", "Every day at 02:30"],
  ["Mon 04:00", "Mondays at 04:00"],
  ["Mon..Fri *-*-* 04:00:00", "Weekdays at 04:00"],
  ["Tue..Thu 04:00", ""],
  ["*-*-* *:20:00", "Every hour at :20"],
  ["*-*-* *:00/15:00", "Every 15 minutes"],
  ["Mon,Wed *-*-* 04:00:00", ""],
])("%s reads %j", (expr, words) => {
  expect(scheduleText(expr)).toBe(words)
})
