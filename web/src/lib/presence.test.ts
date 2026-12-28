import { afterEach, beforeEach, expect, test, vi } from "vitest"
import { request } from "@/api/client"
import { stubFetch } from "@/test/utils"
import { UNATTENDED_HEADER, presenceHeader, watchPresence } from "./presence"

const MINUTE = 60_000
let stop: () => void
const report = vi.fn()

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] })
  report.mockClear()
  stop = watchPresence(report)
  window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }))
  presenceHeader()
  report.mockClear()
})

afterEach(() => {
  stop()
  vi.useRealTimers()
})

test("a request counts as use for a minute after a key, a press or a turn of the wheel", () => {
  for (const use of ["keydown", "pointerdown", "wheel", "touchmove"]) {
    vi.advanceTimersByTime(MINUTE)
    vi.setSystemTime(Date.now() + MINUTE)
    expect(presenceHeader(), `before ${use}`).toEqual({ [UNATTENDED_HEADER]: "1" })
    window.dispatchEvent(new Event(use))
    expect(presenceHeader(), use).toEqual({})
  }
})

test("a page that reads by itself says so in its requests", async () => {
  stubFetch({ "GET /api/v1/x": { body: {} } })
  const sent = vi.spyOn(globalThis, "fetch")
  await request("GET", "/api/v1/x")
  vi.setSystemTime(Date.now() + MINUTE)
  await request("GET", "/api/v1/x")
  expect(sent.mock.calls.map(([, init]) => new Headers(init?.headers).get(UNATTENDED_HEADER))).toEqual([null, "1"])
})

test("use that sends no request, such as typing in a terminal, is told every five minutes", () => {
  for (let i = 0; i < 11; i++) {
    vi.setSystemTime(Date.now() + MINUTE)
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }))
  }
  expect(report).toHaveBeenCalledTimes(2)
  vi.setSystemTime(Date.now() + 4 * MINUTE)
  window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }))
  presenceHeader()
  vi.setSystemTime(Date.now() + 4 * MINUTE)
  window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }))
  expect(report).toHaveBeenCalledTimes(3)
})
