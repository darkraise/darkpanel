import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test } from "vitest"
import { ok, onController, onHost, press, showHeadscale, type, WEB_1 } from "@/test/headscale-stubs"
import { makeChange, makePlan, type FetchCall, type StubResponse } from "@/test/utils"
import { behindOwn, hostIdOf, policies, servers } from "./fixtures"
import type { Policy } from "./types"

// A policy takes long to type, and nothing but its author may drop it.

const SET = "headscale.policy.set"
const LABEL = "Access policy (HuJSON)"
const TYPED = "// an hour of work\n"
const editor = () => screen.findByLabelText<HTMLTextAreaElement>(LABEL)
const sent = (calls: FetchCall[]) => calls.filter((c) => c.path.endsWith("/plan")).map((c) => (c.body as { input: Record<string, unknown> }).input)

// leaving tells whether the browser would ask before it closed the page.
const leaving = () => !window.dispatchEvent(new Event("beforeunload", { cancelable: true }))

test("what was typed is there again after a look at other pages, and the browser asks before it closes", async () => {
  showHeadscale(`/headscale/${WEB_1}/policy`)
  await editor()
  expect(leaving()).toBe(false)
  await type(LABEL, TYPED)
  await press("Devices", "link")
  await screen.findByRole("table", { name: "Devices" })
  expect(leaving()).toBe(true)
  await press("All servers", "link")
  await press("hs.example.com", "link")
  await press("Policy", "link")
  expect((await editor()).value).toBe(policies.tags.text + TYPED)

  await press("Discard edits")
  await press("Discard")
  expect((await editor()).value).toBe(policies.tags.text)
  expect(leaving()).toBe(false)
})

test("a text that is as it was stored is no edit", async () => {
  showHeadscale(`/headscale/${WEB_1}/policy`)
  await type(LABEL, "x")
  await userEvent.setup().type(await editor(), "{Backspace}")
  expect(screen.getByRole("button", { name: "Discard edits" }).hasAttribute("disabled")).toBe(true)
  await waitFor(() => expect(leaving()).toBe(false))
})

test("discarding asks first, and keeping goes back to the text", async () => {
  showHeadscale(`/headscale/${WEB_1}/policy`)
  await type(LABEL, TYPED)
  await press("Discard edits")
  const asked = await screen.findByRole("alert")
  expect(within(asked).getByText("Discard what you typed?")).toBeTruthy()
  await press("Keep editing")
  expect((await editor()).value).toContain(TYPED)
  expect(document.activeElement).toBe(await editor())
  expect(screen.queryByText("Discard what you typed?")).toBeNull()
})

test("a text that is dropped while the server checks it is not reviewed", async () => {
  let answer: ((plan: StubResponse) => void) | undefined
  showHeadscale(`/headscale/${WEB_1}/policy`, { [onHost(SET, "plan")]: () => new Promise((resolve) => (answer = resolve)) })
  await type(LABEL, TYPED)
  await press("Review changes")
  await waitFor(() => expect(answer).toBeDefined())
  await press("Discard edits")
  await press("Discard")
  await act(async () => answer!({ body: makePlan(SET, { hostId: WEB_1 }) }))
  expect((await editor()).value).toBe(policies.tags.text)
  expect(screen.queryByRole("dialog")).toBeNull()
})

test("what was typed for a server goes with it", async () => {
  const REMOVE = "headscale.server.remove"
  const change = makeChange(REMOVE, null, { hostId: WEB_1 })
  const { server, status } = behindOwn(servers.fine)
  showHeadscale(`/headscale/${WEB_1}/policy`, {
    [onController("headscale.server.list")]: ok({ servers: [server] }), [onHost("headscale.server.status")]: ok(status),
    [onHost(REMOVE, "plan")]: { body: makePlan(REMOVE, { hostId: WEB_1 }) }, [onHost(REMOVE, "apply")]: { body: change }, "GET /api/v1/changes/c1": { body: change },
  })
  await type(LABEL, TYPED)
  await press("Actions for hs.example.com")
  await press("Remove", "menuitem")
  await press("Review change")
  await press("Remove")
  await screen.findByRole("heading", { level: 1, name: "Headscale" })
  expect(leaving()).toBe(false)
})

describe("once somebody else has stored another policy", () => {
  // The controller refuses the base of the one that was typed, and the page reads the new one.
  async function open() {
    let stored: Policy = policies.tags
    const { calls } = showHeadscale(`/headscale/${WEB_1}/policy`, {
      [onHost("headscale.policy.get")]: () => ok(stored),
      [onHost(SET, "plan")]: ({ body }) =>
        (body as { input: { base: string } }).input.base === policies.changed.hash
          ? { body: makePlan(SET, { hostId: WEB_1 }) }
          : { status: 409, body: { code: "headscale.policy_changed", detail: "somebody changed the policy since you opened it", status: 409 } },
    })
    await type(LABEL, TYPED)
    stored = policies.changed
    await press("Review changes")
    await screen.findByText("The policy changed since you opened it.")
    expect(screen.getByText("Loading it replaces what you typed.")).toBeTruthy()
    return calls
  }

  test("what was typed can be reviewed against it", async () => {
    const calls = await open()
    expect(screen.getByRole("button", { name: "Review changes" }).hasAttribute("disabled")).toBe(true)
    await press("Review mine against it")
    expect(await screen.findByRole("dialog", { name: "Change the policy of hs.example.com" })).toBeTruthy()
    expect(sent(calls).map((input) => input.base)).toEqual([policies.tags.hash, policies.changed.hash])
    expect(sent(calls)[1]!.text).toBe(policies.tags.text + TYPED)
  })

  test("loading it asks before it replaces what was typed", async () => {
    await open()
    await press("Load it")
    await press("Keep editing")
    expect((await editor()).value).toContain(TYPED)
    await press("Load it")
    await press("Discard")
    expect((await editor()).value).toBe(policies.changed.text)
    expect(screen.queryByText("The policy changed since you opened it.")).toBeNull()
  })
})

test("the line is not added under a policy that is being typed", async () => {
  const { server, status } = servers.lineMissing
  const change = makeChange(SET, null, { hostId: WEB_1 })
  showHeadscale(`/headscale/${WEB_1}/policy`, {
    [onController("headscale.server.list")]: ok({ servers: [server] }), [onHost("headscale.server.status")]: ok(status), [onHost("headscale.policy.get")]: ok(policies.lineMissing),
    [onHost(SET, "plan")]: { body: makePlan(SET, { hostId: WEB_1 }) }, [onHost(SET, "apply")]: { body: change }, "GET /api/v1/changes/c1": { body: change },
  })
  const add = () => screen.findByRole("button", { name: "Add the line" })
  expect((await add()).hasAttribute("disabled")).toBe(false)
  await type(LABEL, TYPED)
  for (const page of ["Policy", "Overview"]) {
    await press(page, "link")
    expect((await add()).hasAttribute("disabled"), page).toBe(true)
    expect(document.getElementById((await add()).getAttribute("aria-describedby")!)!.textContent).toBe("Save or discard what you typed in the policy first.")
  }
  await press("Policy", "link")
  await press("Discard edits")
  await press("Discard")
  await press("Add the line")
  expect(await screen.findByRole("dialog", { name: "Add the line to the policy of hs.example.com" })).toBeTruthy()
})

test("what was typed for one server is not offered for another", async () => {
  const other = { ...servers.fine.server, hostId: hostIdOf("web-2"), host: "web-2", domain: "lab.example.com", url: "https://lab.example.com" }
  showHeadscale(`/headscale/${WEB_1}/policy`, {
    [onController("headscale.server.list")]: ok({ servers: [servers.fine.server, other] }),
    [onHost("headscale.server.status", "read", "web-2")]: ok({ ...servers.fine.status, url: other.url, domain: other.domain }),
    [onHost("headscale.policy.get", "read", "web-2")]: ok(policies.changed),
  })
  await type(LABEL, TYPED)
  await press("All servers", "link")
  await press("lab.example.com", "link")
  await press("Policy", "link")
  expect((await editor()).value).toBe(policies.changed.text)
})
