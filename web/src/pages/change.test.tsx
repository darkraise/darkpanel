import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { expect, test } from "vitest"
import { changeQueryKey } from "@/api/client"
import type { Change, Effect, ObserveResult, Step } from "@/api/types"
import { renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { ChangePage } from "./change"

function cpgChange(over: Partial<Change> = {}): Change {
  return {
    id: "c1", hostId: "h1", action: "cdx.rule.set", version: 1, class: "compensable", state: "needs_repair", actor: "user:u1",
    createdAt: "2026-10-23T08:00:00Z", updatedAt: "2026-10-23T08:05:00Z", revertDeadline: null, output: null,
    error: { code: "core.needs_repair", message: "the provider's answer was lost", cause: "cloud.uncertain_outcome" },
    compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null, ...over,
  }
}

function cpgEffect(over: Partial<Effect> = {}): Effect {
  return {
    changeId: "c1", seq: 1, kind: "create", resource: "cdx.key:?darkpanel-c1", local: false, inverseLocal: false,
    commitBy: "2026-10-23T08:10:00Z", state: "unresolved", reason: "uncertain", before: { state: null }, after: { state: { tags: ["a"] } },
    post: null, undoTo: null, undoResource: "", current: null, resolution: "", resolvedBy: "", resolvedAt: null, ...over,
  }
}

function cpgObserve(over: Partial<ObserveResult["observation"]> = {}, allowed: ObserveResult["allowed"] = null): ObserveResult {
  return {
    effect: cpgEffect(),
    observation: { current: { state: { tags: ["a"] } }, resource: "cdx.key:k1", matches: 1, candidates: null, exclusive: true, ...over },
    allowed,
  }
}

function cpgRender(routes: Record<string, StubHandler>, path = "/changes/c1") {
  const calls = stubFetch(routes)
  renderWithProviders(
    <Routes>
      <Route path="/changes/:changeId" element={<ChangePage />} />
    </Routes>,
    { path },
  )
  return calls
}

test("shows the change with its error, cause and links", async () => {
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange({ parentChangeId: "p9", repairedBy: "r7" }) },
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
  })
  expect((await screen.findByRole("heading", { level: 1, name: "cdx.rule.set" })).textContent).toBe("cdx.rule.set")
  expect(screen.getByText("Needs repair").textContent).toBe("Needs repair")
  expect(within(screen.getByRole("list", { name: "Progress" })).getByText("Apply").closest("li")?.getAttribute("data-status")).toBe("error")
  expect(screen.getByRole("alert").textContent).toBe("core.needs_repair: the provider's answer was lostCause: cloud.uncertain_outcome")
  expect(screen.getByRole("link", { name: "p9" }).getAttribute("href")).toBe("/changes/p9")
  expect(screen.getByRole("link", { name: "r7" }).getAttribute("href")).toBe("/changes/r7")
  expect((await screen.findByText("No single steps were recorded.")).textContent).toBe("No single steps were recorded.")
})

const VERIFY = { code: "core.verify_failed", message: "the service did not start" }

test.each<[string, Partial<Change>, string[]]>([
  ["completed", { state: "completed", error: null }, ["Plan ok", "Confirm ok", "Apply ok"]],
  ["being undone", { state: "undoing", error: null }, ["Plan ok", "Confirm ok", "Apply ok", "Undo info"]],
  ["undone", { state: "reverted", error: null }, ["Plan ok", "Confirm ok", "Apply ok", "Undo ok"]],
  ["taken back because it failed", { state: "reverted", error: VERIFY }, ["Plan ok", "Confirm ok", "Apply error"]],
  ["failed", { state: "failed", error: VERIFY }, ["Plan ok", "Confirm ok", "Apply error"]],
])("the progress of a change that is %s", async (_, over, steps) => {
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange(over) },
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
  })
  const items = within(await screen.findByRole("list", { name: "Progress" })).getAllByRole("listitem")
  expect(items.map((li) => `${li.lastElementChild!.textContent} ${li.dataset.status}`)).toEqual(steps)
})

test("a DNS record in doubt is told in the words of the DNS pages, with the engine's own at hand", async () => {
  const raw = "unresolved effects: 1 cloudflare.record:?e0cca/A/www.example.com (uncertain)"
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange({ action: "cloudflare.record.create", error: { code: "core.needs_repair", message: raw, cause: "cloud.uncertain_outcome" } }) },
    "GET /api/v1/changes/c1/effects": { body: { effects: [cpgEffect()] } },
  })
  const alert = await screen.findByRole("alert")
  const told = within(alert).getByText(/^Cloudflare did not say/)
  // It is this page that the dialog and the toast send people to.
  expect(told.textContent).not.toContain("Open the change")
  const own = within(alert).getByText(new RegExp(raw.replace(/[?().]/g, "\\$&")))
  expect(own.closest("details")?.open).toBe(false)
  await userEvent.click(within(alert).getByText("Details"))
  expect(own.closest("details")?.open).toBe(true)
  expect(own.closest("details")?.textContent).toContain("cloud.uncertain_outcome")
})

test("a composite that failed says why without the engine's account of its step", async () => {
  const message = "step attach (backups.repo.attach/v1 on host h1): child k2 is failed: backups.restic_failed: ssh: Permission denied (publickey)."
  const error = { code: "core.child_failed", message }
  const step: Step = { id: "attach", ordinal: 1, host: "h1", action: "backups.repo.attach/v1", state: "undone", attempt: 1, childChangeId: "k2", earlierChildChangeIds: null, childDeadline: null, error }
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange({ class: "composite", state: "reverted", error }) },
    "GET /api/v1/changes/c1/steps": { body: { steps: [step] } },
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
  })
  const reason = "ssh: Permission denied (publickey)."
  expect(within(await screen.findByRole("alert")).getByText(reason)).toBeTruthy()
  expect(within(await screen.findByRole("table", { name: "Steps" })).getByText(reason)).toBeTruthy()
  expect(screen.getByText(new RegExp("child k2 is failed")).closest("details")?.open).toBe(false)
})

test("a composite lists its steps in order with links to their changes", async () => {
  const steps: Step[] = [
    { id: "ports", ordinal: 2, host: "h1", action: "cdx.ports.open/v1", state: "pending", attempt: 0, childChangeId: "", earlierChildChangeIds: null, childDeadline: null, error: null },
    { id: "network", ordinal: 1, host: "h1", action: "cdx.net.create/v1", state: "applied", attempt: 1, childChangeId: "k1", earlierChildChangeIds: null, childDeadline: null, error: null },
  ]
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange({ class: "composite", error: null, state: "applying" }) },
    "GET /api/v1/changes/c1/steps": { body: { steps } },
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
  })
  const section = await screen.findByRole("region", { name: "Steps" })
  const rows = await within(section).findAllByRole("row")
  expect(rows.slice(1).map((r) => within(r).getAllByRole("cell")[1]?.textContent)).toEqual(["network", "ports"])
  expect(within(section).getByRole("link", { name: "k1" }).getAttribute("href")).toBe("/changes/k1")
})

// Where a table stands as cards, this label is all that names a value.
test("each value of the steps and effects carries the name of its column", async () => {
  const step: Step = { id: "network", ordinal: 1, host: "h1", action: "cdx.net.create/v1", state: "applied", attempt: 1, childChangeId: "", earlierChildChangeIds: null, childDeadline: null, error: null }
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange({ class: "composite" }) },
    "GET /api/v1/changes/c1/steps": { body: { steps: [step] } },
    "GET /api/v1/changes/c1/effects": { body: { effects: [cpgEffect()] } },
  })
  for (const name of ["Steps", "Effects"]) {
    const [head, row] = (await screen.findByRole<HTMLTableElement>("table", { name })).rows
    const columns = [...head!.cells].map((c) => c.textContent)
    expect([columns.length, [...row!.cells].map((c) => c.dataset.label)]).toEqual([5, columns])
  }
})

test("an unresolved effect is previewed before it is accepted", async () => {
  const calls = cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange() },
    "GET /api/v1/changes/c1/effects": () => ({
      body: { effects: [calls.some((c) => c.path.endsWith("/resolve")) ? cpgEffect({ state: "accepted", resolution: "accept", resolvedBy: "user:u1" }) : cpgEffect()] },
    }),
    "GET /api/v1/changes/c1/effects/1/observe": { body: cpgObserve() },
    "POST /api/v1/changes/c1/effects/1/resolve": { body: cpgEffect({ state: "accepted", resolution: "accept" }) },
  })
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Preview effect 1" }))
  const dialog = await screen.findByRole("dialog", { name: "Resolve effect 1" })
  expect((await within(dialog).findByLabelText("Now")).textContent).toBe('{\n  "tags": [\n    "a"\n  ]\n}')
  expect(within(dialog).getByLabelText("Before").textContent).toBe("null")
  await user.click(within(dialog).getByRole("button", { name: "Accept as it is" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(calls.find((c) => c.path.endsWith("/resolve"))?.body).toEqual({ resolution: "accept" })
  expect((await screen.findByText("accept by user:u1")).textContent).toBe("accept by user:u1")
})

test("a preview writes out the characters that nobody sees", async () => {
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange() },
    "GET /api/v1/changes/c1/effects": { body: { effects: [cpgEffect({ after: { state: { comment: "a\u202eb" } } })] } },
    "GET /api/v1/changes/c1/effects/1/observe": { body: cpgObserve({ current: { state: { comment: "Ask Mia first\u202e", text: "one\ntwo" } } }) },
  })
  await userEvent.click(await screen.findByRole("button", { name: "Preview effect 1" }))
  const dialog = await screen.findByRole("dialog", { name: "Resolve effect 1" })
  expect((await within(dialog).findByLabelText("Now")).textContent).toBe(['{', String.raw`  "comment": "Ask Mia first\u202e",`, String.raw`  "text": "one\ntwo"`, '}'].join("\n"))
  expect(within(dialog).getByLabelText("Intended").textContent).toBe(['{', String.raw`  "comment": "a\u202eb"`, '}'].join("\n"))
})

test("a DNS record that cannot be looked at says so in the words of the DNS pages", async () => {
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange({ action: "cloudflare.record.create" }) },
    "GET /api/v1/changes/c1/effects": { body: { effects: [cpgEffect()] } },
    "GET /api/v1/changes/c1/effects/1/observe": { status: 502, body: { type: "about:blank", title: "Provider rate limit", status: 502, detail: "Provider rate limit", code: "cloud.rate_limited" } },
  })
  await userEvent.click(await screen.findByRole("button", { name: "Preview effect 1" }))
  expect((await within(await screen.findByRole("dialog")).findByRole("alert")).textContent).toBe("Cloudflare was asked too often. Try again in 5 minutes.")
})

test("several matching objects need a choice before reconcile, and allowed limits the resolutions", async () => {
  const calls = cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange() },
    "GET /api/v1/changes/c1/effects": { body: { effects: [cpgEffect()] } },
    "GET /api/v1/changes/c1/effects/1/observe": {
      body: cpgObserve(
        {
          matches: 2, resource: "", exclusive: false,
          candidates: [{ resource: "cdx.key:k1", state: { state: {} } }, { resource: "cdx.key:k2", state: { state: {} } }],
        },
        ["reconcile"],
      ),
    },
    "POST /api/v1/changes/c1/effects/1/resolve": { body: cpgEffect({ state: "made", resolution: "reconcile" }) },
  })
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Preview effect 1" }))
  const dialog = await screen.findByRole("dialog", { name: "Resolve effect 1" })
  const reconcile = await within(dialog).findByRole("button", { name: "Reconcile" })
  expect(within(dialog).queryByRole("button", { name: "Accept as it is" })).toBeNull()
  expect(reconcile.hasAttribute("disabled")).toBe(true)
  await user.click(within(dialog).getByRole("radio", { name: "cdx.key:k2" }))
  await user.click(reconcile)
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/resolve"))?.body).toEqual({ resolution: "reconcile", resource: "cdx.key:k2" }))
})

// cpgTwoMatches is an observation of a created key that two objects match.
const cpgTwoMatches = cpgObserve({
  matches: 2, resource: "", exclusive: false,
  candidates: [{ resource: "cdx.key:k1", state: { state: {} } }, { resource: "cdx.key:k2", state: { state: {} } }],
})

test("accept sends no resource even after a candidate was picked", async () => {
  const calls = cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange() },
    "GET /api/v1/changes/c1/effects": { body: { effects: [cpgEffect()] } },
    "GET /api/v1/changes/c1/effects/1/observe": { body: cpgTwoMatches },
    "POST /api/v1/changes/c1/effects/1/resolve": { body: cpgEffect({ state: "accepted", resolution: "accept" }) },
  })
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Preview effect 1" }))
  const dialog = await screen.findByRole("dialog", { name: "Resolve effect 1" })
  await user.click(await within(dialog).findByRole("radio", { name: "cdx.key:k2" }))
  await user.click(within(dialog).getByRole("button", { name: "Accept as it is" }))
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("/resolve"))?.body).toEqual({ resolution: "accept" }))
})

test("an update of the change keeps an open resolve dialog and its pick", async () => {
  let updatedAt = "2026-10-23T08:05:00Z"
  const calls = stubFetch({
    "GET /api/v1/changes/c1": () => ({ body: cpgChange({ updatedAt }) }),
    "GET /api/v1/changes/c1/effects": { body: { effects: [cpgEffect()] } },
    "GET /api/v1/changes/c1/effects/1/observe": { body: cpgTwoMatches },
  })
  const { client } = renderWithProviders(
    <Routes>
      <Route path="/changes/:changeId" element={<ChangePage />} />
    </Routes>,
    { path: "/changes/c1" },
  )
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Preview effect 1" }))
  const dialog = await screen.findByRole("dialog", { name: "Resolve effect 1" })
  await user.click(await within(dialog).findByRole("radio", { name: "cdx.key:k2" }))
  updatedAt = "2026-10-23T08:06:00Z"
  await client.invalidateQueries({ queryKey: changeQueryKey("c1") })
  await waitFor(() => expect(calls.filter((c) => c.path === "/api/v1/changes/c1/effects")).toHaveLength(2))
  const still = screen.getByRole("dialog", { name: "Resolve effect 1" })
  expect(within(still).getByRole("radio", { name: "cdx.key:k2" }).getAttribute("aria-checked")).toBe("true")
})

test("a refused resolution keeps the dialog open with the reason", async () => {
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange() },
    "GET /api/v1/changes/c1/effects": { body: { effects: [cpgEffect()] } },
    "GET /api/v1/changes/c1/effects/1/observe": { body: cpgObserve() },
    "POST /api/v1/changes/c1/effects/1/resolve": {
      status: 409,
      body: { type: "about:blank", title: "Change busy", status: 409, detail: "resolve after 08:10", code: "core.change_busy" },
    },
  })
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Preview effect 1" }))
  const dialog = await screen.findByRole("dialog", { name: "Resolve effect 1" })
  await user.click(await within(dialog).findByRole("button", { name: "Accept as it is" }))
  expect((await within(dialog).findByRole("alert")).textContent).toBe("resolve after 08:10")
})

test("a repair that an open effect stands in the way of leads to it", async () => {
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange() },
    "GET /api/v1/changes/c1/effects": { body: { effects: [cpgEffect({ seq: 1, state: "made" }), cpgEffect({ seq: 2 })] } },
    "GET /api/v1/changes/c1/effects/2/observe": { body: cpgObserve() },
    "POST /api/v1/changes/c1/repair": {
      status: 409,
      body: { type: "about:blank", title: "Needs repair", status: 409, detail: "change c1 has an unresolved effect: resolve its effects first", code: "core.needs_repair" },
    },
  })
  const user = userEvent.setup()
  await screen.findByText(/^How effect 2 ended is open/)
  await user.click(screen.getByRole("button", { name: "Repair" }))
  await user.click(await screen.findByRole("button", { name: "Preview the open effect" }))
  expect(await screen.findByRole("dialog", { name: "Resolve effect 2" })).toBeTruthy()
})

test.each([
  ["unresolved", "Reconcile only after you removed the cause: Repair then undoes what is not back yet."],
  ["made", "Or an admin presses Release, which frees the lock and leaves everything as it is."],
  ["accepted", "Press Repair, which finishes this change and frees the lock."],
] as const)("a change that needs repair says what to do when its effect is %s", async (state, said) => {
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange() },
    "GET /api/v1/changes/c1/effects": { body: { effects: [cpgEffect({ seq: 1, state })] } },
  })
  expect(await screen.findByText(said)).toBeTruthy()
})

test("an unknown change shows the API's error", async () => {
  cpgRender({
    "GET /api/v1/changes/zz": {
      status: 404,
      body: { type: "about:blank", title: "Change not found", status: 404, detail: "no change zz", code: "change.not_found" },
    },
  }, "/changes/zz")
  expect(await screen.findByRole("heading", { level: 1, name: "Change not found" })).toBeTruthy()
  expect(screen.getByText("No change has the id zz.")).toBeTruthy()
  expect(screen.getByRole("link", { name: "Open the audit log" }).getAttribute("href")).toBe("/audit")
})

test.each([
  ["Repair", "compensable", () => screen.getByRole("heading", { level: 1 })],
  // Its composite can be released while it runs, so the group stays.
  ["Decide step", "composite", () => screen.getByRole("region", { name: "Actions" })],
] as const)("%s that starts in place takes itself away and gives its focus to what stays", async (name, kind, holder) => {
  let state: Change["state"] = "needs_repair"
  const now = () => ({ body: cpgChange({ class: kind, state }) })
  cpgRender({
    "GET /api/v1/changes/c1": now,
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
    "GET /api/v1/changes/c1/steps": { body: { steps: [{ id: "network", ordinal: 1, host: "h1", action: "cdx.net.create/v1", state: "applying", attempt: 1, childChangeId: "k1", earlierChildChangeIds: null, childDeadline: null, error: null }] } },
    "POST /api/v1/changes/c1/repair": () => {
      state = "recovering"
      return { status: 202, body: { change: now().body } }
    },
  })
  const user = userEvent.setup()
  const button = await screen.findByRole("button", { name })
  if (kind === "composite") await user.click(screen.getByRole("radio", { name: "network (applying)" }))
  button.focus()
  await user.keyboard("{Enter}")
  await waitFor(() => expect(button.isConnected).toBe(false))
  await waitFor(() => expect(document.activeElement).toBe(holder()))
})

test("a failure that put itself back says so and offers no undo", async () => {
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange({ class: "compensable", state: "failed", compensatedBy: null, noUndo: true, nothingLeft: true }) },
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
  })
  await screen.findByLabelText("Kind: Nothing left to undo")
  expect(screen.queryByRole("button", { name: "Undo" })).toBeNull()
})

test("a change says in words what it did to what, and keeps the ids as facts", async () => {
  const calls = cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange({ action: "backups.destination.delete", class: "irreversible", hostId: null, state: "completed", error: null, compensatedBy: null }) },
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
    "POST /api/v1/actions/core.audit.list/v1/read": {
      body: { output: { entries: [{ id: "a1", at: "2026-10-19T08:00:00Z", actor: "user:u1", hostId: null, action: "backups.destination.delete", version: 1, phase: "apply", changeId: "c1", input: { id: "01MAV42M6S6PQFAYGE0CDD61FR" }, object: "nas", result: "ok", errorCode: null, source: null }], nextBefore: null } },
    },
  })
  await screen.findByRole("heading", { level: 1, name: "Delete a backup destination" })
  expect((await screen.findByLabelText("Object: nas")).getAttribute("title")).toBe("01MAV42M6S6PQFAYGE0CDD61FR")
  screen.getByLabelText("Kind: Cannot be undone")
  screen.getByLabelText("Action: backups.destination.delete")
  expect(calls.find((c) => c.path.includes("core.audit.list"))?.body).toEqual({ input: { changeId: "c1", limit: 20 } })
})

test.each<[what: string, change: Partial<Change>, input: object, way: string]>([
  ["a module that its page turns off", { action: "core.module.enable", hostId: null, compensatedBy: "core.module.disable" }, { hostId: "h9", moduleId: "console" }, "/hosts/h9/console"],
  ["an action of a host's module", { action: "docker.container.start", compensatedBy: "docker.container.stop" }, { container: "web" }, "/hosts/h1/docker"],
  ["a module that no page turns off", { action: "core.module.enable", hostId: null, compensatedBy: "core.module.disable" }, { hostId: "h9", moduleId: "metrics" }, "darkpanel module disable --host-id h9 --module-id metrics"],
])("the way back leads to where it is: %s", async (_, change, input, way) => {
  cpgRender({
    "GET /api/v1/changes/c1": { body: cpgChange({ state: "completed", error: null, ...change }) },
    "GET /api/v1/changes/c1/effects": { body: { effects: [] } },
    "POST /api/v1/actions/core.audit.list/v1/read": {
      body: { output: { entries: [{ id: "a1", at: "2026-10-19T08:00:00Z", actor: "user:u1", hostId: null, action: change.action, version: 1, phase: "apply", changeId: "c1", input, result: "ok", errorCode: null, source: null }], nextBefore: null } },
    },
  })
  const title = change.compensatedBy === "core.module.disable" ? "Turn off a module" : "Stop a container"
  if (way.startsWith("/")) expect((await screen.findByRole("link", { name: title })).getAttribute("href")).toBe(way)
  else expect((await screen.findByRole("group", { name: "Way back, on the command line" })).textContent).toContain(way)
})
