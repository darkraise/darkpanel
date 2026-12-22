import { createElement, type ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, renderHook, waitFor } from "@testing-library/react"
import { expect, test, vi } from "vitest"
import { ApiError } from "@/api/client"
import type { FieldError } from "@/api/types"
import { stubFetch } from "@/test/utils"
import { useFormPlan } from "./form-plan"

const ACTION = "wireguard.network.create"

// refusedBy submits a form with the fields name and hosts whose plan is refused,
// and answers what the form then shows.
async function refusedBy(problem: { status?: number; code: string; detail: string; errors?: FieldError[] }, explain?: (err: unknown) => unknown) {
  const { status = 400, ...rest } = problem
  const calls = stubFetch({ [`POST /api/v1/actions/${ACTION}/v1/plan`]: { status, body: { type: "about:blank", title: "", status, ...rest } } })
  const client = new QueryClient()
  const wrapper = ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client }, children)
  const { result } = renderHook(() => useFormPlan({ action: ACTION, fields: ["name", "hosts"], onPlanned: () => {}, explain }), { wrapper })
  act(() => result.current.submit(document.createElement("form"), { name: "office" }))
  await waitFor(() => expect(calls).toHaveLength(1))
  await waitFor(() => expect(result.current.busy).toBe(false))
  return result.current.refused
}

test("each refused item of a list is kept under its place, and the first of them for the list", async () => {
  const errors = [
    { path: "/name", message: "exists already" },
    { path: "/hosts/2", message: "is offline" },
    { path: "/hosts/11/address", message: "is no address" },
    { path: "/hosts/2/address", message: "is no address either" },
    { path: "/mtu", message: "is too small" },
  ]
  expect(await refusedBy({ code: "request.invalid_input", detail: "Invalid input", errors })).toEqual({
    name: "exists already",
    hosts: "is offline",
    "hosts/2": "is offline",
    "hosts/11": "is no address",
  })
})

test("a page puts an error in words of its own, those at its fields too", async () => {
  const words = (err: unknown) =>
    err instanceof ApiError && err.code === "cloud.rate_limited" ? new ApiError(err.status, err.code, "Cloudflare was asked too often.", err.fields.map((f) => ({ ...f, message: `${f.message}, says Cloudflare` }))) : err
  const limited = { status: 503, code: "cloud.rate_limited", detail: "Rate limited" }
  expect(await refusedBy(limited, words)).toEqual({ "": "Cloudflare was asked too often." })
  expect(await refusedBy({ ...limited, errors: [{ path: "/name", message: "is taken" }] }, words)).toEqual({ name: "is taken, says Cloudflare" })
  expect(await refusedBy({ status: 409, code: "lock.held", detail: "another change holds the lock" }, words)).toEqual({ "": "another change holds the lock" })
})

test("a code dialog that was closed is no error to explain", async () => {
  const explain = vi.fn((err: unknown) => err)
  expect(await refusedBy({ status: 403, code: "auth.step_up_required", detail: "enter an authenticator code" }, explain)).toEqual({})
  expect(explain).not.toHaveBeenCalled()
})
