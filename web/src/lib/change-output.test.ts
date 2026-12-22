import { afterEach, expect, test, vi } from "vitest"
import { ApiError } from "@/api/client"
import { stubFetch } from "@/test/utils"
import { takeChangeOutput } from "./change-output"

const OUTPUT = "POST /api/v1/changes/c1/output"

afterEach(() => vi.unstubAllGlobals())

test("answers the change's output", async () => {
  stubFetch({ [OUTPUT]: { body: { value: { password: "p" } } } })
  expect(await takeChangeOutput("c1")).toEqual({ password: "p" })
})

test("answers null when the output was taken before", async () => {
  stubFetch({ [OUTPUT]: { status: 404, body: { status: 404, detail: "no change c1", code: "change.not_found" } } })
  expect(await takeChangeOutput("c1")).toBeNull()
})

test("passes on any other refusal", async () => {
  stubFetch({ [OUTPUT]: { status: 503, body: { status: 503, detail: "try again", code: "unavailable" } } })
  await expect(takeChangeOutput("c1")).rejects.toBeInstanceOf(ApiError)
})
