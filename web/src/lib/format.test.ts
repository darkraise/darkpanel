import { afterEach, describe, expect, test, vi } from "vitest"
import { formatAgo, formatBytes, formatDay, formatDuration, formatTime, formatTimeExact, formatUptime, zoneNote } from "./format"

afterEach(() => void vi.unstubAllEnvs())

describe("formatBytes", () => {
  test.each([
    [0, "0 B"],
    [512, "512 B"],
    [1536, "1.5 KiB"],
    [8589934592, "8.0 GiB"],
    [107374182400, "100 GiB"],
    [-1, "—"],
    [Number.NaN, "—"],
  ])("%d bytes is %s", (bytes, want) => {
    expect(formatBytes(bytes)).toBe(want)
  })
})

describe("formatDuration", () => {
  test.each([
    [273900, "3 d 4 h 5 min"],
    [14700, "4 h 5 min"],
    [300, "5 min"],
    [42.9, "42 s"],
    [-5, "—"],
  ])("%d seconds is %s", (seconds, want) => {
    expect(formatDuration(seconds)).toBe(want)
  })
})

describe("formatTime", () => {
  test("shows a dash for null and keeps an unparsable value", () => {
    expect(formatTime(null)).toBe("—")
    expect(formatTime("not a time")).toBe("not a time")
  })

  test("formats this year's timestamp as day and 24-hour time in the browser's locale", () => {
    const iso = `${new Date().getFullYear()}-10-19T08:30:00Z`
    const want = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(new Date(iso))
    expect(formatTime(iso)).toBe(want)
    expect(formatTime(iso)).toMatch(/\d{2}:\d{2}$/)
    expect(formatTime(iso)).not.toContain(String(new Date().getFullYear()))
  })

  test("names the year of a timestamp from another year", () => {
    const iso = "2020-10-19T08:30:00Z"
    const want = new Intl.DateTimeFormat(undefined, { year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(new Date(iso))
    expect(formatTime(iso)).toBe(want)
    expect(formatTime(iso)).toContain("2020")
  })
})

describe("formatDay", () => {
  const thisYear = new Date().getFullYear()
  const day = (iso: string, options: Intl.DateTimeFormatOptions) => new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", ...options }).format(new Date(iso))

  test("leaves out this year unless it is asked for", () => {
    const iso = `${thisYear}-06-12T12:00:00Z`
    expect(formatDay(iso)).toBe(day(iso, {}))
    expect(formatDay(iso)).not.toContain(String(thisYear))
    expect(formatDay(iso, true)).toBe(day(iso, { year: "numeric" }))
  })

  test("names another year", () => {
    expect(formatDay("2020-06-12T12:00:00Z")).toBe(day("2020-06-12T12:00:00Z", { year: "numeric" }))
  })

  test.each(["Pacific/Honolulu", "UTC", "Pacific/Kiritimati"])("in %s a day without a time is that day", (zone) => {
    vi.stubEnv("TZ", zone)
    for (const iso of ["2020-01-01", `${thisYear + 1}-01-01`]) expect(formatDay(iso)).toBe(day(iso, { year: "numeric", timeZone: "UTC" }))
    expect(formatDay("2020-01-01T00:00:00Z")).toBe(day("2020-01-01T00:00:00Z", { year: "numeric", timeZone: zone }))
  })

  test("keeps a text that is no day", () => {
    expect(formatDay("")).toBe("")
  })
})

describe("formatUptime", () => {
  test.each([
    [59, "59 s"],
    [3_660, "1 h 1 min"],
    [3_553_200, "41 d 3 h"],
    [90_061, "1 d 1 h"],
  ])("%d seconds read %s", (seconds, want) => {
    expect(formatUptime(seconds)).toBe(want)
  })
})

describe("formatAgo", () => {
  test.each([
    ["2026-12-12T09:39:30Z", "Just now"],
    ["2026-12-12T09:41:00Z", "Just now"],
    ["2026-12-12T08:41:00Z", "59 min ago"],
    ["2026-12-12T00:40:00Z", "9 h ago"],
    ["2026-12-10T09:41:00Z", "1 d ago"],
    ["soon", "soon"],
  ])("%s is %s", (iso, want) => {
    expect(formatAgo(iso, Date.parse("2026-12-12T09:40:00Z"))).toBe(want)
  })
})

describe("zoneNote", () => {
  test.each([
    ["Etc/UTC", "UTC", false],
    ["Asia/Ho_Chi_Minh", "Asia/Ho_Chi_Minh", false],
    ["Asia/Ho_Chi_Minh", "Asia/Saigon", false],
    ["Asia/Kolkata", "Asia/Calcutta", false],
    ["Asia/Ho_Chi_Minh", "Europe/Berlin", true],
    ["Mars/Olympus_Mons", "UTC", true],
    [undefined, "UTC", false],
  ])("a host in %s seen from %s", (host, own, told) => {
    vi.stubEnv("TZ", own)
    expect(zoneNote(host) !== null).toBe(told)
  })
})

test("formatTimeExact tells two moments of one minute apart", () => {
  const [a, b] = ["2026-10-24T08:00:05Z", "2026-10-24T08:00:42Z"].map(formatTimeExact)
  expect(a).toMatch(/05$/)
  expect(b).toMatch(/42$/)
  expect(formatTimeExact("not a time")).toBe("not a time")
})
