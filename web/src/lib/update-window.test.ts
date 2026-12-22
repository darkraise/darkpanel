import { describe, expect, test } from "vitest"
import { windowErrors } from "./update-window"

const SHORT = { end: "The window is at least 1 hour long" }

describe("windowErrors", () => {
  test.each<[string, string, object]>([
    ["03:00", "05:00", {}],
    ["23:30", "00:30", {}],
    ["23:30", "00:29", SHORT],
    ["03:00", "03:59", SHORT],
    ["03:00", "03:00", SHORT],
    ["3:00", "05:00", { start: "Use a time such as 02:00" }],
    ["03:00", "24:00", { end: "Use a time such as 04:00" }],
    ["", "", { start: "Use a time such as 02:00", end: "Use a time such as 04:00" }],
  ])("%s to %s", (start, end, want) => {
    expect(windowErrors(start, end)).toEqual(want)
  })
})
