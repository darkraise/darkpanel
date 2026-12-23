import { screen, within } from "@testing-library/react"
import { expect, test } from "vitest"
import { ok, onController, onHost, pick, press, showHeadscale, type, WEB_1 } from "@/test/headscale-stubs"
import { makeChange, makePlan } from "@/test/utils"
import { servers } from "./fixtures"

// A host ends a change as failed whether it made something or not: a server can go silent right
// after it did what was asked.

const REGISTER = "headscale.node.register"
const NONE = "No device was added."
const MAYBE = "Look at Devices: it may have been let in all the same."
const effect = (state: string) => ({ changeId: "c1", seq: 1, kind: "create", resource: "headscale-node:8", state })

test.each([
  ["nothing was made", { body: { effects: [] } }, NONE],
  ["what was made is undone", { body: { effects: [effect("skipped"), effect("undone")] } }, NONE],
  ["it was made, and the server went silent then", { body: { effects: [effect("made")] } }, MAYBE],
  ["nobody knows whether it was made", { body: { effects: [effect("unresolved")] } }, MAYBE],
  ["its effects cannot be read", { status: 500, body: { code: "internal", detail: "boom", status: 500 } }, MAYBE],
])("a device is let in, and the change ends failed: %s", async (_, effects, said) => {
  const change = makeChange(REGISTER, null, { hostId: WEB_1, state: "failed", error: { code: "headscale.not_ready", message: "the container runs, but does not answer" } })
  showHeadscale(`/headscale/${WEB_1}`, {
    [onHost(REGISTER, "plan")]: { body: makePlan(REGISTER, { hostId: WEB_1 }) }, [onHost(REGISTER, "apply")]: { body: change }, "GET /api/v1/changes/c1": { body: change }, "GET /api/v1/changes/c1/effects": effects,
  })
  await press("Add device")
  await type("Paste the link or the code it shows", "hskey-authreq-abcdefghijklmnopqrstuvwx")
  await pick("Whose device is it?", "alice")
  await press("Review change")
  await press("Apply")
  const alert = (await screen.findByText("The container runs, but does not answer.")).closest<HTMLElement>("[role=alert]")!
  expect(await within(alert).findByText(said)).toBeTruthy()
  for (const other of [NONE, MAYBE].filter((t) => t !== said)) expect(within(alert).queryByText(other)).toBeNull()
})

const UPDATE = "headscale.server.update"

test.each([
  ["undone", "hs.example.com runs Headscale 0.29.8, as before."],
  ["made", "Look at its version: it may run 0.29.9 all the same."],
])("a server is updated, and the change ends failed with its effect %s", async (state, said) => {
  const { server, status } = servers.updateAvailable
  const change = makeChange(UPDATE, null, { hostId: WEB_1, state: "failed", error: { code: "headscale.not_ready", message: "the container runs, but does not answer" } })
  showHeadscale(`/headscale/${WEB_1}`, {
    [onController("headscale.server.list")]: ok({ servers: [server] }), [onHost("headscale.server.status")]: ok(status),
    [onHost(UPDATE, "plan")]: { body: makePlan(UPDATE, { hostId: WEB_1 }) }, [onHost(UPDATE, "apply")]: { body: change }, "GET /api/v1/changes/c1": { body: change },
    "GET /api/v1/changes/c1/effects": { body: { effects: [effect(state)] } },
  })
  await press("Actions for hs.example.com")
  await press("Update to 0.29.9", "menuitem")
  await press("Apply")
  const alert = (await screen.findByText("The container runs, but does not answer.")).closest<HTMLElement>("[role=alert]")!
  expect(await within(alert).findByText(said)).toBeTruthy()
})
