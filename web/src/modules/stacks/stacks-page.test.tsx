import { useState } from "react"
import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { afterEach, describe, expect, test, vi } from "vitest"
import { changeQueryKey } from "@/api/client"
import type { Change, Scope, Session } from "@/api/types"
import { StepUpProvider } from "@/components/step-up-dialog"
import { restrictedRefusal, stackDetail, stackDetailWorst, stacksBehind, stacksDefault, type M12Stack } from "@/modules/m12-fixtures"
import { adminSession, makeChange, makeHost, makePlan, memberSession, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import StacksRoutes from "./routes"

const HOST = "POST /api/v1/hosts/h1/actions"
const LIST = `${HOST}/stacks.stack.list/v1/read`
const GET = `${HOST}/stacks.stack.get/v1/read`
const FETCH = `${HOST}/stacks.stack.fetch/v1/read`
const PLAN = (verb: string) => `${HOST}/stacks.stack.${verb}/v1/plan`
const ok = (output: unknown): StubResponse => ({ body: { output } })
const problem = (status: number, code: string, detail: string, errors?: { path: string; message: string }[]): StubResponse => ({ status, body: { type: "about:blank", title: detail, status, detail, code, errors } })

const HEAD = stackDetail.head
const SHORT = HEAD.slice(0, 7)
const RUNS = stackDetail.deployed.slice(0, 7)
const ACTIONS = ["deploy", "update", "set-secrets", "rotate-key", "trust", "untrust", "edit", "delete"].map((verb) => `stacks.stack.${verb}`)
const STEP_UP = ["set-secrets", "rotate-key", "trust"].map((verb) => `stacks.stack.${verb}`)

type Ends = "completed" | "applying" | "failed"

interface Options {
  scope?: Scope
  session?: Session
  // How the changes end, in the order the page applies them.
  ends?: Ends[]
  // What a failed change says.
  error?: { code: string; message: string }
  routes?: Record<string, StubHandler>
  stepUp?: boolean
}

// Hosts keeps the tab mounted when the host changes.
function Hosts() {
  const [host, setHost] = useState("h1")
  return (
    <>
      <button onClick={() => setHost("h2")}>Next host</button>
      <StacksRoutes hostId={host} />
    </>
  )
}

let ids = 0

// setup renders the tab with one stack, four commits behind; every action
// plans and applies.
function setup({ scope = "admin", session = adminSession, ends = [], error = { code: "unavailable", message: "container shop-api-1 is unhealthy" }, routes = {}, stepUp = false }: Options = {}) {
  const planned: { action: string; input: Record<string, unknown> }[] = []
  const changes: { change: Change; end: Ends }[] = []
  const start = ids
  let elevated = !stepUp
  const answers: Record<string, StubHandler> = {}
  for (const action of ACTIONS) {
    answers[`${HOST}/${action}/v1/plan`] = (c) => {
      if (STEP_UP.includes(action) && !elevated) return problem(403, "auth.step_up_required", "enter an authenticator code to continue")
      const { input } = c.body as { input: Record<string, unknown> }
      planned.push({ action, input })
      return { body: makePlan(action, { hostId: "h1", confirmation: action === "stacks.stack.delete" ? String(input.name) : null }) }
    }
    answers[`${HOST}/${action}/v1/apply`] = () => {
      ids++
      changes.push({ change: makeChange(action, null, { id: `s${ids}`, hostId: "h1", class: "compensable", state: "applying" }), end: ends[changes.length] ?? "completed" })
      return { status: 202, body: changes[changes.length - 1]!.change }
    }
  }
  for (let i = 0; i < 3; i++) {
    answers[`GET /api/v1/changes/s${start + i + 1}`] = () => {
      const { change, end } = changes[i]!
      return { body: { ...change, state: end, error: end === "failed" ? error : null } }
    }
  }
  const calls = stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost()] }),
    "POST /api/v1/actions/core.user.directory/v1/read": ok({ users: [{ id: "01JE000000000000000000U001", username: "mira" }] }),
    "GET /api/v1/hosts/h1/modules/stacks/availability": { body: { module: "stacks", available: true, reason: null, actions: [] } },
    "POST /api/v1/auth/step-up": () => {
      elevated = true
      return { status: 204 }
    },
    [LIST]: ok({ stacks: stacksBehind }),
    [GET]: ok(stackDetail),
    ...answers,
    ...routes,
  })
  const ui = (
    <StepUpProvider>
      <Hosts />
      <Toaster />
    </StepUpProvider>
  )
  const { client } = renderWithProviders(ui, { hostScope: scope, session })
  const finish = async (n: number, end: Ends) => {
    changes[n]!.end = end
    await client.invalidateQueries({ queryKey: changeQueryKey(changes[n]!.change.id) })
  }
  return { calls, planned, finish, client, user: userEvent.setup() }
}

type User = ReturnType<typeof userEvent.setup>

const one = (over: Partial<M12Stack>) => ({ [LIST]: ok({ stacks: [{ ...stacksDefault[0]!, ...over }] }), [GET]: ok({ ...stackDetail, ...stacksDefault[0]!, commits: [], ...over }) })
const gone = () => waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
const toasted = (title: string) => waitFor(() => expect([...document.querySelectorAll(".dr-toast-title")].map((t) => t.textContent)).toContain(title))

async function press(user: User, name: string | RegExp) {
  const button = await screen.findByRole("button", { name })
  await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false))
  await user.click(button)
}

async function menu(user: User, of: string, item: string) {
  await press(user, `Actions for ${of}`)
  await user.click(await screen.findByRole("menuitem", { name: item }))
}

async function openSheet(user: User, name = "shop") {
  await press(user, name)
  const sheet = await screen.findByRole("dialog", { name })
  await within(sheet).findByText("Repository access")
  return sheet
}

afterEach(() => {
  toast.dismiss()
  vi.unstubAllGlobals()
})

describe("the stacks", () => {
  test("shows the repository, commits, trust and containers of each", async () => {
    setup({ routes: { [LIST]: ok({ stacks: stacksDefault }) } })
    const shop = await screen.findByRole("row", { name: /^shop/ })
    for (const text of ["git@github.com:acme/shop-deploy.git", "main", RUNS, "Up to date", "On", "3 of 3"]) expect(within(shop).getByText(text)).toBeTruthy()
    expect(within(screen.getByRole("row", { name: /^monitoring/ })).getByText("3 behind")).toBeTruthy()
    expect(within(screen.getByRole("row", { name: /^traefik/ })).getByText("Trusted with root")).toBeTruthy()
  })

  test("names every state it cannot show in numbers", async () => {
    const base = stacksDefault[0]!
    const stacks: M12Stack[] = [
      { ...base, name: "new", deployed: "", head: "", behind: null, fetchedAt: "", fetchResult: "", running: 0, containers: 0 },
      { ...base, name: "blind", running: null, containers: null, fetchResult: "auth_failed" },
      { ...base, name: "busy", auto: { commit: base.head, result: "started", code: "", changeId: "c9", at: "" } },
      { ...stacksBehind[0]!, name: "stuck" },
    ]
    setup({ routes: { [LIST]: ok({ stacks }) } })
    const row = async (name: string) => within(await screen.findByRole("row", { name: new RegExp(`^${name}`) }))
    for (const text of ["Not deployed", "Not fetched yet"]) expect((await row("new")).getByText(text)).toBeTruthy()
    for (const text of ["Unknown", "Fetch failed"]) expect((await row("blind")).getByText(text)).toBeTruthy()
    expect((await row("busy")).getByText("Deploying")).toBeTruthy()
    expect((await row("stuck")).getByText("Stopped")).toBeTruthy()
  })

  test("where Compose cannot run, says why and disables what needs it", async () => {
    const issue = { reason: "/usr/local/lib/docker/cli-plugins/docker-compose is a symlink", command: "sudo rm /usr/local/lib/docker/cli-plugins/docker-compose" }
    const { user } = setup({ routes: { [LIST]: ok({ stacks: stacksBehind, composeIssue: issue }) } })
    expect(await screen.findByText(`${issue.reason}.`)).toBeTruthy()
    expect(screen.getByText(issue.command)).toBeTruthy()
    expect((screen.getByRole("button", { name: "Add stack" }) as HTMLButtonElement).disabled).toBe(true)
    await press(user, "Actions for shop")
    const items = await screen.findAllByRole("menuitem")
    expect(items.filter((i) => i.getAttribute("aria-disabled") === "true").map((i) => i.textContent)).toEqual(["Deploy", "Update"])
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull())
    const sheet = await openSheet(user)
    expect(within(sheet).getByText("Compose cannot run on this host")).toBeTruthy()
    const off = within(sheet).getAllByRole("button").filter((b) => (b as HTMLButtonElement).disabled)
    expect(off.map((b) => b.textContent)).toEqual(["Deploy", "Update"])
  })

  test("a failed read has Retry", async () => {
    let fail = true
    const { user } = setup({ routes: { [LIST]: () => (fail ? problem(503, "unavailable", "the host is offline") : ok({ stacks: stacksDefault })) } })
    expect(await screen.findByText("Couldn't load the stacks: the host is offline")).toBeTruthy()
    fail = false
    await press(user, "Retry")
    expect(await screen.findByRole("table", { name: "Stacks" })).toBeTruthy()
  })

  test.each<[Scope, number]>([["admin", 1], ["operate", 0]])("with none, it says what a stack is, and who may (%s) adds one", async (scope, buttons) => {
    setup({ scope, routes: { [LIST]: ok({ stacks: [] }) } })
    expect(await screen.findByText("No stacks yet")).toBeTruthy()
    expect(screen.queryByRole("table")).toBeNull()
    expect(screen.queryAllByRole("button", { name: "Add stack" })).toHaveLength(buttons)
  })
})

describe("roles", () => {
  test("a viewer reads everything but the key and is offered no action", async () => {
    const { user } = setup({ scope: "read", session: memberSession() })
    await screen.findByRole("table", { name: "Stacks" })
    expect(screen.queryByRole("button", { name: /^(Actions|Add stack)/ })).toBeNull()
    const sheet = await openSheet(user)
    expect(within(sheet).getByText("Raise the worker count to 4")).toBeTruthy()
    expect(within(sheet).getByText(stackDetail.hostKeyFingerprint)).toBeTruthy()
    expect(within(sheet).getByText("DATABASE_URL")).toBeTruthy()
    expect(within(sheet).getAllByRole("button").map((b) => b.getAttribute("aria-label") ?? b.textContent)).toEqual(["Close"])
    expect(document.body.innerHTML).not.toContain(stackDetail.publicKey)
  })

  test("an operator checks, deploys and updates, and no more", async () => {
    const { user, calls } = setup({ scope: "operate", session: memberSession() })
    await press(user, "Actions for shop")
    expect(screen.queryByText("Add stack")).toBeNull()
    expect((await screen.findAllByRole("menuitem")).map((i) => i.textContent)).toEqual(["Deploy", "Check now", "Update"])
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull())
    const sheet = await openSheet(user)
    expect(within(sheet).getAllByRole("button").map((b) => b.getAttribute("aria-label") ?? b.textContent)).toEqual(["Deploy", "Check now", "Update", "Copy deploy key", "Close"])
    // The directory of users is a fleet admin's.
    expect(calls.some((c) => c.path.includes("core.user.directory"))).toBe(false)
    expect(within(sheet).getAllByText("Another user")).toHaveLength(2)
  })
})

describe("the stack sheet", () => {
  test("shows the commits behind, the fetch, the stop, the deploys, the key and the secret names", async () => {
    const { user } = setup()
    const sheet = await openSheet(user)
    expect(within(sheet).getByText("git@github.com:acme/shop-deploy.git, branch main")).toBeTruthy()
    expect(within(sheet).getByText("Commits behind: 4 behind")).toBeTruthy()
    expect(within(sheet).getAllByRole("listitem").slice(0, 4).map((li) => li.textContent)).toEqual(stackDetail.commits.map((c) => `${c.hash.slice(0, 7)}${c.subject}${c.author}`))
    expect(within(sheet).getByText("Fetched")).toBeTruthy()
    expect(within(sheet).getByText(`Auto-deploy stopped at ${SHORT}`)).toBeTruthy()
    for (const text of ["The deploy was refused: stacks.restricted.", "A new commit or a deploy by hand starts it again."]) expect(within(sheet).getByText(text)).toBeTruthy()
    const history = within(sheet).getByRole("table", { name: "Deploy history" })
    for (const text of ["Auto-deploy", "Deployed", "Another user"]) expect(within(history).getAllByText(text).length).toBeGreaterThan(0)
    expect(await within(history).findByText("mira")).toBeTruthy()
    const { from, changeId } = stackDetail.deploys[1]!
    const rolledBack = within(history).getByText(`Rolled back to ${from.slice(0, 7)}`).closest("tr")!
    expect(within(rolledBack).getByRole("link").getAttribute("href")).toBe(`/changes/${changeId}`)
    expect((within(sheet).getByLabelText("Deploy key") as HTMLInputElement).value).toBe(stackDetail.publicKey)
    expect(within(sheet).getByText("Host key pinned").nextElementSibling?.textContent).toBe(stackDetail.hostKeyFingerprint)
    expect(within(sheet).getByRole("list", { name: "Env values" }).textContent).toBe("DATABASE_URLSMTP_PASSWORD")
  })

  test("50 commits show ten first, and the list takes the focus with the rest", async () => {
    const { user } = setup({ routes: { [GET]: ok({ ...stackDetailWorst, name: "shop" }) } })
    const sheet = await openSheet(user)
    const list = within(sheet).getByRole("list", { name: "Commits waiting" })
    expect(within(sheet).getByText("Commits behind: 50+ behind")).toBeTruthy()
    expect(within(list).getAllByRole("listitem")).toHaveLength(10)
    await press(user, "Show more")
    expect(within(list).getAllByRole("listitem")).toHaveLength(50)
    expect(document.activeElement).toBe(list)
  })

  test("a stack never deployed says where its branch is and offers no Update", async () => {
    const { user } = setup({ routes: one({ deployed: "", behind: null, hostKey: "Host key trusted on first use" }) })
    const sheet = await openSheet(user)
    expect(within(sheet).getByText("First deploy")).toBeTruthy()
    expect(within(sheet).getByText(`Branch main is at ${RUNS}.`)).toBeTruthy()
    expect(within(sheet).queryByRole("button", { name: "Update" })).toBeNull()
  })

  test.each<[string, Partial<M12Stack> & { credentials?: boolean; hostKeyFingerprint?: string }, string[]]>([
    ["a key refused before the first fetch", { deployed: "", head: "", behind: null, fetchResult: "auth_failed", hostKey: "Host key trusted on first use", hostKeyFingerprint: undefined }, ["Sign-in refused", "The Git host did not accept this stack's sign-in.", "Known after the first fetch"]],
    ["another host key", { fetchResult: "host_key_mismatch" }, ["Host key mismatch", "The server showed another host key than the one this stack trusts."]],
    ["a token not stored", { auth: "token", hostKey: undefined, credentials: false }, ["HTTPS user and token, not stored yet"]],
    ["a token stored", { auth: "token", hostKey: undefined, credentials: true }, ["HTTPS user and token, stored"]],
    ["a trusted stack", { trusted: true }, ["Trusted with root"]],
    ["an automatic deploy that runs", { auto: { commit: HEAD, result: "started", code: "", changeId: "c9", at: "" } }, [`Auto-deploy of ${SHORT} is running`]],
  ])("says what is so with %s", async (_, over, texts) => {
    const { user } = setup({ routes: one(over) })
    const sheet = await openSheet(user)
    for (const text of texts) expect(within(sheet).getByText(text)).toBeTruthy()
  })

  test.each([
    ["unavailable", "The deploy failed: unavailable."],
    // What a deploy that was cut off leaves.
    ["", "The deploy failed."],
  ])("a stop by a failed deploy with the code %j leads to its change", async (code, text) => {
    const { user } = setup({ routes: one({ autoDeploy: true, auto: { commit: stacksDefault[0]!.head, result: "failed", code, changeId: "c7", at: "" } }) })
    const sheet = await openSheet(user)
    expect(within(sheet).getByText(text)).toBeTruthy()
    expect(within(sheet).getByRole("link", { name: "View change" }).getAttribute("href")).toBe("/changes/c7")
  })

  test("a failed read has Retry and keeps the actions", async () => {
    let fail = true
    const { user } = setup({ routes: { [GET]: () => (fail ? problem(503, "unavailable", "the host is offline") : ok(stackDetail)) } })
    await press(user, "shop")
    const sheet = await screen.findByRole("dialog", { name: "shop" })
    expect(await within(sheet).findByText("Couldn't load the stack: the host is offline")).toBeTruthy()
    expect(within(sheet).getByRole("button", { name: "Deploy" })).toBeTruthy()
    fail = false
    await press(user, "Retry")
    expect(await within(sheet).findByRole("table", { name: "Deploy history" })).toBeTruthy()
  })

  test("a read that fails after it answered says so, has Retry, and keeps the list and the sheet", async () => {
    let fail = false
    const answer = (output: unknown) => () => (fail ? problem(503, "unavailable", "the host is offline") : ok(output))
    const { user, client } = setup({ routes: { [LIST]: answer({ stacks: stacksBehind }), [GET]: answer(stackDetail) } })
    const table = await screen.findByRole("table", { name: "Stacks" })
    const sheet = await openSheet(user)
    const history = within(sheet).getByRole("table", { name: "Deploy history" })
    fail = true
    await act(() => client.invalidateQueries({ queryKey: ["resource", "h1"] }))
    const error = await within(sheet).findByText("Couldn't load the stack: the host is offline")
    expect(await screen.findByText("Couldn't load the stacks: the host is offline")).toBeTruthy()
    expect([table.isConnected, history.isConnected]).toEqual([true, true])
    fail = false
    await user.click(within(sheet).getByRole("button", { name: "Retry" }))
    await waitFor(() => expect(error.isConnected).toBe(false))
    expect(history.isConnected).toBe(true)
    // Not the title of the warning that stands above the error.
    await waitFor(() => expect(document.activeElement).toBe(within(sheet).getByRole("heading", { level: 2, name: "shop" })))
  })

  // A page whose stack is deleted here, or by someone else, while its sheet is
  // open. The list asks Docker, so it answers later than the sheet's own read.
  function deletable() {
    const state = { deleted: false }
    const listed: (() => void)[] = []
    const setUp = setup({
      ends: ["applying"],
      routes: {
        [LIST]: () => (state.deleted ? new Promise<StubResponse>((resolve) => listed.push(() => resolve(ok({ stacks: [] })))) : ok({ stacks: stacksBehind })),
        [GET]: () => (state.deleted ? problem(404, "not_found", "stack shop does not exist") : ok(stackDetail)),
      },
    })
    return { ...setUp, state, listed }
  }

  test("a stack deleted from its own sheet closes the sheet and is no failed read", async () => {
    const { user, finish, state, listed, calls } = deletable()
    const sheet = await openSheet(user)
    await user.click(within(sheet).getByRole("button", { name: "Delete" }))
    await press(user, "Review change")
    const change = await screen.findByRole("dialog", { name: "Delete stack shop" })
    await user.type(await within(change).findByLabelText("Type shop to confirm"), "shop")
    await user.click(within(change).getByRole("button", { name: "Delete" }))
    await within(change).findByText("Applying")
    const read = () => calls.filter((c) => c.path.includes("stacks.stack.get")).length
    const before = read()
    state.deleted = true
    await act(() => finish(0, "completed"))
    await within(change).findByTestId("change-done")
    await waitFor(() => expect(read()).toBeGreaterThan(before))
    await act(() => new Promise((resolve) => setTimeout(resolve, 50)))
    expect(sheet.isConnected).toBe(true)
    expect(screen.queryByText(/Couldn't load/)).toBeNull()
    expect(listed).toHaveLength(1)
    await act(async () => listed[0]!())
    await waitFor(() => expect(sheet.isConnected).toBe(false))
    expect(screen.queryByText(/Couldn't load/)).toBeNull()
  })

  test("a sheet whose stack someone else deleted has the list read again, and closes with it", async () => {
    const { user, client, state, listed } = deletable()
    const sheet = await openSheet(user)
    state.deleted = true
    await act(() => client.invalidateQueries({ queryKey: ["resource", "h1", "stacks", "stack.get"] }))
    await waitFor(() => expect(listed).toHaveLength(1))
    expect(within(sheet).queryByText(/does not exist/)).toBeNull()
    await act(async () => listed[0]!())
    await waitFor(() => expect(sheet.isConnected).toBe(false))
  })

  test("Escape closes a dialog above the sheet and leaves the sheet", async () => {
    const { user } = setup()
    await openSheet(user)
    for (const [button, dialog] of [["Edit", "Edit stack shop"], ["Edit secrets", "Edit secrets of shop"], ["Rotate key", "Rotate the deploy key of shop"], ["Update", "Update shop"], ["Trust", "Trust stack shop"]] as const) {
      await press(user, button)
      await screen.findByRole("dialog", { name: dialog })
      await user.keyboard("{Escape}")
      await waitFor(() => expect(screen.queryByRole("dialog", { name: dialog })).toBeNull())
      expect(screen.getByRole("dialog", { name: "shop" })).toBeTruthy()
    }
    await user.keyboard("{Escape}")
    await gone()
  })
})

describe("a deploy", () => {
  test("runs the branch head, says what it waits for and reads the stack again", async () => {
    const { user, planned, finish, calls } = setup({ scope: "operate", ends: ["applying"] })
    await openSheet(user)
    await press(user, "Deploy")
    expect(await screen.findByRole("dialog", { name: `Deploy shop at ${SHORT}` })).toBeTruthy()
    await press(user, "Apply")
    expect(await screen.findByText("Deploying: waits up to 2 min for health")).toBeTruthy()
    expect(planned).toEqual([{ action: "stacks.stack.deploy", input: { name: "shop", commit: HEAD } }])
    const reads = calls.filter((c) => c.path.includes("stack.get")).length
    await finish(0, "completed")
    expect(await screen.findByTestId("change-done")).toBeTruthy()
    expect(screen.queryByText("Deploying: waits up to 2 min for health")).toBeNull()
    await toasted(`shop runs ${SHORT}`)
    await waitFor(() => expect(calls.filter((c) => c.path.includes("stack.get")).length).toBeGreaterThan(reads))
  })

  test("closed while it runs, the row says so and its end is told", async () => {
    const { user, finish } = setup({ ends: ["applying"] })
    await menu(user, "shop", "Deploy")
    await press(user, "Apply")
    await screen.findByRole("link", { name: "View change" })
    await user.keyboard("{Escape}")
    await gone()
    await toasted(`Still running: Deploy shop at ${SHORT}`)
    expect(within(screen.getByRole("row", { name: /^shop/ })).getByText("Deploying")).toBeTruthy()
    await finish(0, "failed")
    await toasted(`Failed: Deploy shop at ${SHORT}`)
    expect(within(screen.getByRole("row", { name: /^shop/ })).queryByText("Deploying")).toBeNull()
  })

  test.each<[string, Scope, string]>([
    ["an admin", "admin", "Remove these keys, or trust the stack to let its containers hold root."],
    ["an operator", "operate", "Remove these keys, or ask an admin to trust the stack to let its containers hold root."],
  ])("a plan the policy refuses lists each service and key to %s", async (_, scope, advice) => {
    const sentence = "the untrusted stack policy refuses compose.yaml: service agent: privileged; an admin can trust the stack to lift it"
    const { user } = setup({ scope, routes: { [PLAN("deploy")]: problem(422, restrictedRefusal.code, sentence, restrictedRefusal.errors) } })
    await menu(user, "shop", "Deploy")
    const refused = await screen.findByRole("table", { name: "Refused keys" })
    expect(within(refused).getAllByRole("row").slice(1).map((r) => [...r.querySelectorAll("td")].map((c) => c.textContent))).toEqual([
      ["compose.yaml", "agent", "privileged"],
      ["compose.yaml", "agent", "volumes[0]"],
      ["compose.override.yaml", "web", "network_mode"],
      ["compose.override.yaml", "web", "cap_add"],
    ])
    expect(screen.getByText("The policy for untrusted stacks refused this deploy")).toBeTruthy()
    expect(screen.getByText(advice)).toBeTruthy()
    expect(screen.queryByText(sentence)).toBeNull()
    expect((screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement).disabled).toBe(true)
  })

  test.each<[string, string[], string]>([
    ["alone", ["build"], ""],
    ["with others", ["build", "privileged"], " Remove the other keys, or trust the stack to let its containers hold root."],
  ])("a refused build section, %s, is nothing that trust helps with", async (_, keys, rest) => {
    const errors = keys.map((key) => ({ path: `/services/web/${key}`, message: "compose.yaml" }))
    const { user } = setup({ routes: { [PLAN("deploy")]: problem(422, restrictedRefusal.code, "refused", errors) } })
    await menu(user, "shop", "Deploy")
    await screen.findByRole("table", { name: "Refused keys" })
    expect(screen.getByRole("alert").textContent).toBe(
      "The policy for untrusted stacks refused this deployDarkpanel builds no images. " +
        `Publish the image and name it with image: in place of build:.${rest || " "}`,
    )
  })

  test("another refusal of a plan shows its sentence", async () => {
    const busy = "a fetch or a deploy of stack shop is running; plan again when it ends"
    const { user } = setup({ routes: { [PLAN("deploy")]: problem(409, "core.change_busy", busy) } })
    await menu(user, "shop", "Deploy")
    expect((await screen.findByRole("alert")).textContent).toBe(busy)
    expect(screen.queryByRole("table", { name: "Refused keys" })).toBeNull()
  })

  test("a refusal at the apply shows its sentence", async () => {
    const message = `the untrusted stack policy refuses service agent: privileged; an admin can trust the stack to lift it; nothing was pulled or started`
    const { user } = setup({ ends: ["failed"], error: { code: "stacks.restricted", message } })
    await menu(user, "shop", "Deploy")
    await press(user, "Apply")
    expect(await screen.findByText(message)).toBeTruthy()
  })
})

describe("a check", () => {
  const answer = (over: object) => ok({ name: "shop", deployed: stackDetail.deployed, head: HEAD, commits: stackDetail.commits, fetchedAt: "", result: "ok", ...over })

  test.each<[string, StubResponse, string, string]>([
    ["new commits", answer({}), "shop checked", "4 behind"],
    ["nothing new", answer({ head: stackDetail.deployed, commits: [] }), "shop checked", "Up to date"],
    ["a refused sign-in", answer({ result: "auth_failed" }), "Couldn't fetch shop", "The Git host did not accept this stack's sign-in."],
    ["a host that does not answer", problem(503, "unavailable", "the host is offline"), "Couldn't fetch shop", "the host is offline"],
  ])("tells %s and reads the stacks again", async (_, response, title, text) => {
    const { user, calls } = setup({ scope: "operate", routes: { [FETCH]: response } })
    await menu(user, "shop", "Check now")
    await toasted(title)
    expect(document.querySelector(".dr-toast-description")?.textContent).toBe(text)
    expect(calls.filter((c) => c.path.includes("stack.fetch")).map((c) => c.body)).toEqual([{ input: { name: "shop" } }])
    await waitFor(() => expect(calls.filter((c) => c.path.includes("stack.list")).length).toBe(2))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Actions for shop" })))
  })

  test("the row says so while it runs", async () => {
    let end: (r: StubResponse) => void = () => {}
    const { user } = setup({ scope: "operate", routes: { [FETCH]: () => new Promise((resolve) => (end = resolve)) } })
    await menu(user, "shop", "Check now")
    const row = within(screen.getByRole("row", { name: /^shop/ }))
    expect((await row.findByText("Checking")).closest("[role=status]")).toBeTruthy()
    end(answer({}))
    await waitFor(() => expect(row.queryByText("Checking")).toBeNull())
  })

  test("one that ends on the next host's page tells nothing", async () => {
    let end: (r: StubResponse) => void = () => {}
    const { user, calls } = setup({ routes: { [FETCH]: () => new Promise((resolve) => (end = resolve)) } })
    await menu(user, "shop", "Check now")
    await waitFor(() => expect(calls.some((c) => c.path.includes("stack.fetch"))).toBe(true))
    await user.click(screen.getByText("Next host"))
    end(answer({}))
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(document.querySelector(".dr-toast-title")).toBeNull()
  })
})

test("with the Docker module off, the tab says that image updates wait", async () => {
  const WAITS = "Automatic image updates wait: the Docker module is off"
  const module = { id: "docker", version: 1, enabled: false, available: true, reason: null, checkedAt: null }
  const { user } = setup({ routes: { "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost({ modules: [module] })] }) } })
  expect(await screen.findByText(WAITS)).toBeTruthy()
  await user.click(screen.getByText("Next host"))
  await waitFor(() => expect(screen.queryByText(WAITS)).toBeNull())
})

describe("the secrets of a stack", () => {
  const form = async (user: User) => {
    await menu(user, "shop", "Edit secrets")
    const dialog = await screen.findByRole("dialog", { name: "Edit secrets of shop" })
    await within(dialog).findByRole("list", { name: "Env values" })
    return dialog
  }

  test("saves a new value, a removal and a new pair, and asks for the code first", async () => {
    const { user, planned } = setup({ stepUp: true })
    const dialog = await form(user)
    const saved = within(dialog).getByLabelText<HTMLInputElement>("New value of DATABASE_URL")
    expect([saved.type, saved.value]).toEqual(["password", ""])
    expect(within(dialog).queryByLabelText("HTTPS token")).toBeNull()
    await user.type(saved, "postgresql://new")
    await user.click(within(dialog).getByRole("button", { name: "Remove SMTP_PASSWORD" }))
    expect(within(dialog).getByText("Removed when you save")).toBeTruthy()
    expect(document.activeElement).toBe(within(dialog).getByRole("button", { name: "Keep SMTP_PASSWORD" }))
    await user.type(within(dialog).getByLabelText("Variable 1 name"), "API_KEY")
    await user.type(within(dialog).getByLabelText("Variable 1 value"), "k-1")
    await press(user, "Review change")
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await press(user, "Verify")
    expect(await screen.findByRole("dialog", { name: "Save the secrets of shop" })).toBeTruthy()
    await press(user, "Apply")
    await toasted("Secrets of shop saved")
    expect(planned).toEqual([{ action: "stacks.stack.set-secrets", input: { name: "shop", env: { DATABASE_URL: "postgresql://new", API_KEY: "k-1" }, removeEnv: ["SMTP_PASSWORD"] } }])
  })

  test("a removal can be taken back, and nothing changed is said", async () => {
    const { user, planned } = setup()
    const dialog = await form(user)
    await user.click(within(dialog).getByRole("button", { name: "Remove SMTP_PASSWORD" }))
    await user.click(within(dialog).getByRole("button", { name: "Keep SMTP_PASSWORD" }))
    await press(user, "Review change")
    expect(within(dialog).getByRole("alert").textContent).toBe("Nothing has changed yet.")
    expect(planned).toEqual([])
  })

  test("a name or value the host cannot keep is refused at its field, before any plan", async () => {
    const { user, planned } = setup()
    const dialog = await form(user)
    const saidOf = (label: string) => document.getElementById(within(dialog).getByLabelText(label).getAttribute("aria-describedby") ?? "")?.textContent
    await user.type(within(dialog).getByLabelText("New value of DATABASE_URL"), "it's")
    expect(saidOf("New value of DATABASE_URL")).toBe("Use no single quote, and no backslash at the end")
    await user.clear(within(dialog).getByLabelText("New value of DATABASE_URL"))
    await user.type(within(dialog).getByLabelText("Variable 1 name"), "SMTP_PASSWORD")
    expect(saidOf("Variable 1 name")).toBe("SMTP_PASSWORD is listed twice")
    await press(user, "Add value")
    const second = within(dialog).getByLabelText("Variable 2 name")
    expect(document.activeElement).toBe(second)
    await user.type(second, "API_KEY")
    await press(user, "Review change")
    expect(saidOf("Variable 2 value")).toBe("Enter a value")
    await waitFor(() => expect(document.activeElement).toBe(within(dialog).getByLabelText("Variable 1 name")))
    await user.click(within(dialog).getByRole("button", { name: "Remove variable 1" }))
    expect(document.activeElement).toBe(within(dialog).getByRole("button", { name: "Add value" }))
    expect((within(dialog).getByLabelText("Variable 1 name") as HTMLInputElement).value).toBe("API_KEY")
    expect(planned).toEqual([])
  })

  test("a pasted value of several lines is refused at its field, since its line breaks would be lost", async () => {
    const { user, planned } = setup()
    const dialog = await form(user)
    const field = (label: string) => within(dialog).getByLabelText<HTMLInputElement>(label)
    const saidOf = (label: string) => document.getElementById(field(label).getAttribute("aria-describedby") ?? "")?.textContent
    const SEVERAL = "The pasted text has several lines and was left out: a value is one line"
    const pem = "-----BEGIN KEY-----\nabc\n-----END KEY-----\n"
    for (const label of ["New value of DATABASE_URL", "Variable 1 value"]) {
      await user.click(field(label))
      await user.paste(pem)
      expect([field(label).value, saidOf(label)]).toEqual(["", SEVERAL])
    }
    // The other changes do not go without the value the user believes is there.
    await user.click(within(dialog).getByRole("button", { name: "Remove SMTP_PASSWORD" }))
    await user.click(within(dialog).getByRole("button", { name: "Remove variable 1" }))
    await press(user, "Review change")
    await waitFor(() => expect(document.activeElement).toBe(field("New value of DATABASE_URL")))
    expect(planned).toEqual([])

    await user.paste("one line\n")
    expect(saidOf("New value of DATABASE_URL")).toBeUndefined()
    await press(user, "Review change")
    expect(await screen.findByRole("dialog", { name: "Save the secrets of shop" })).toBeTruthy()
    expect(planned.map((p) => p.input)).toEqual([{ name: "shop", env: { DATABASE_URL: "one line" }, removeEnv: ["SMTP_PASSWORD"] }])
  })

  test("a pasted token of several lines sends neither an earlier one nor the other changes", async () => {
    const { user, planned } = setup({ routes: one({ auth: "token", hostKey: undefined, credentials: true } as Partial<M12Stack>) })
    const dialog = await form(user)
    const token = within(dialog).getByLabelText<HTMLInputElement>("HTTPS token")
    await user.type(within(dialog).getByLabelText("HTTPS user"), "deploy")
    await user.type(token, "old-token")
    await user.type(within(dialog).getByLabelText("New value of DATABASE_URL"), "postgresql://new")
    await user.tripleClick(token)
    await user.paste("new-\ntoken")
    await press(user, "Review change")
    expect(document.activeElement).toBe(token)
    await user.clear(token)
    await user.clear(within(dialog).getByLabelText("HTTPS user"))
    await user.click(token)
    await user.paste("new-\ntoken")
    await press(user, "Review change")
    expect(document.activeElement).toBe(token)
    expect(planned).toEqual([])
  })

  test("a stored user and token stay, are replaced together or go", async () => {
    const { user, planned } = setup({ routes: one({ auth: "token", hostKey: undefined, credentials: true } as Partial<M12Stack>) })
    const dialog = await form(user)
    expect(within(dialog).getByText("A user and token are stored and stay unless you type others.")).toBeTruthy()
    await user.type(within(dialog).getByLabelText("HTTPS token"), "t-2")
    await press(user, "Review change")
    expect(within(dialog).getByText("Enter the user")).toBeTruthy()
    await user.type(within(dialog).getByLabelText("HTTPS user"), "deploy")
    await press(user, "Review change")
    await screen.findByRole("button", { name: "Apply" })
    await user.keyboard("{Escape}")
    await user.click(await screen.findByRole("checkbox", { name: "Remove the stored user and token" }))
    expect(screen.queryByLabelText("HTTPS token")).toBeNull()
    await press(user, "Review change")
    await waitFor(() => expect(planned.map((p) => p.input)).toEqual([{ name: "shop", httpsUser: "deploy", httpsToken: "t-2" }, { name: "shop", clearHttps: true }]))
  })

  test("what the host still refuses is said, and a failed read has Retry", async () => {
    const refusal = "a stack's env names and values are at most 64 KiB together"
    let fail = true
    const { user } = setup({ routes: { [GET]: () => (fail ? problem(503, "unavailable", "the host is offline") : ok(stackDetail)), [PLAN("set-secrets")]: problem(400, "request.invalid_input", refusal, [{ path: "/env", message: refusal }]) } })
    await menu(user, "shop", "Edit secrets")
    expect(await screen.findByText("Couldn't load the secrets: the host is offline")).toBeTruthy()
    fail = false
    await press(user, "Retry")
    await user.type(await screen.findByLabelText("New value of DATABASE_URL"), "x")
    await press(user, "Review change")
    expect((await screen.findByRole("alert")).textContent).toBe(refusal)
  })
})

describe("a new deploy key", () => {
  const NEW_KEY = "ssh-ed25519 AAAANEW darkpanel-stack-shop"

  test("shows the key that was made, not the one read before, and tries it", async () => {
    let publicKey = stackDetail.publicKey
    let answer: (r: StubResponse) => void = () => {}
    let slow = false
    const read: StubHandler = () => (slow ? new Promise((resolve) => (answer = resolve)) : ok({ ...stackDetail, publicKey }))
    const { user, planned } = setup({ stepUp: true, routes: { [GET]: read, [FETCH]: ok({ name: "shop", deployed: "", head: HEAD, commits: [], fetchedAt: "", result: "ok" }) } })
    await openSheet(user)
    await press(user, "Rotate key")
    expect(await screen.findByText("Fetches fail until the Git host accepts the new key.")).toBeTruthy()
    await press(user, "Review change")
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await press(user, "Verify")
    slow = true
    publicKey = NEW_KEY
    await press(user, "Apply")
    const dialog = await screen.findByRole("dialog", { name: "Add this deploy key to the Git host" })
    expect(within(dialog).getByRole("status", { name: "Loading the deploy key" })).toBeTruthy()
    expect(within(dialog).queryByLabelText("Deploy key")).toBeNull()
    slow = false
    answer(ok({ ...stackDetail, publicKey }))
    expect((await within(dialog).findByLabelText<HTMLInputElement>("Deploy key")).value).toBe(NEW_KEY)
    await user.click(within(dialog).getByRole("button", { name: "Check now" }))
    await toasted("shop fetched with the new key")
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Add this deploy key to the Git host" })).toBeNull())
    expect(planned).toEqual([{ action: "stacks.stack.rotate-key", input: { name: "shop" } }])
  })

  test("of a stack read over HTTPS is for its next repository, with nothing to try yet", async () => {
    const { user } = setup({ routes: one({ auth: "token", hostKey: undefined }) })
    await menu(user, "shop", "Rotate key")
    expect(await screen.findByText("A stack needs a deploy key before it moves to an SSH repository.")).toBeTruthy()
    await press(user, "Review change")
    await press(user, "Apply")
    const dialog = await screen.findByRole("dialog", { name: "Add this deploy key to the new repository" })
    expect((await within(dialog).findByLabelText<HTMLInputElement>("Deploy key")).value).toBe(stackDetail.publicKey)
    expect(within(dialog).queryByRole("button", { name: "Check now" })).toBeNull()
    await user.click(within(dialog).getAllByRole("button", { name: "Close" })[0]!)
    await gone()
  })
})

describe("trust", () => {
  test("says what it gives before it asks for the code", async () => {
    const { user, planned } = setup({ stepUp: true })
    await menu(user, "shop", "Trust")
    const form = await screen.findByRole("dialog", { name: "Trust stack shop" })
    expect(within(form).getByText("A trusted stack skips the policy: its containers can hold root on this host.")).toBeTruthy()
    await press(user, "Review change")
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await press(user, "Verify")
    await press(user, "Apply")
    await toasted("shop is trusted with root")
    expect(planned).toEqual([{ action: "stacks.stack.trust", input: { name: "shop" } }])
  })

  test("a trusted stack offers Untrust, which asks no code", async () => {
    const { user, planned } = setup({ stepUp: true, routes: one({ trusted: true }) })
    await menu(user, "shop", "Untrust")
    await press(user, "Apply")
    await toasted("shop is no longer trusted")
    expect(planned).toEqual([{ action: "stacks.stack.untrust", input: { name: "shop" } }])
  })
})

describe("an edit", () => {
  const form = async (user: User) => {
    await menu(user, "shop", "Edit")
    return screen.findByRole("dialog", { name: "Edit stack shop" })
  }

  test("sends only what changed", async () => {
    const { user, planned } = setup()
    const dialog = await form(user)
    await user.type(within(dialog).getByLabelText("Compose files, one a line"), "\ncompose.override.yaml\n")
    await user.clear(within(dialog).getByLabelText("Check every (minutes)"))
    await user.type(within(dialog).getByLabelText("Check every (minutes)"), "30")
    await user.click(within(dialog).getByRole("switch", { name: "Deploy new commits automatically" }))
    expect(within(dialog).queryByText(/clears/)).toBeNull()
    await press(user, "Review change")
    await press(user, "Apply")
    await toasted("shop saved")
    expect(planned).toEqual([{ action: "stacks.stack.edit", input: { name: "shop", composeFiles: ["compose.yaml", "compose.override.yaml"], pollMinutes: 30, autoDeploy: false } }])
  })

  test("a stored host key line stays unless another is pasted, and goes with SSH", async () => {
    const { user, planned } = setup()
    const dialog = await form(user)
    expect(within(dialog).getByText("A line is stored and stays unless you paste another.")).toBeTruthy()
    await user.type(within(dialog).getByLabelText("Host key line (optional)"), "github.com ssh-ed25519 AAAA")
    await press(user, "Review change")
    await screen.findByRole("button", { name: "Apply" })
    expect(planned[0]!.input).toEqual({ name: "shop", knownHosts: "github.com ssh-ed25519 AAAA" })
    await user.keyboard("{Escape}")
    await user.click(await screen.findByRole("combobox", { name: "Sign-in" }))
    await user.click(await screen.findByRole("option", { name: "None (public repository)" }))
    expect(screen.queryByLabelText("Host key line (optional)")).toBeNull()
    const repository = screen.getByLabelText("Repository")
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("combobox", { name: "Sign-in" })))
    await user.clear(repository)
    await user.type(repository, "https://github.com/acme/shop-deploy.git")
    await press(user, "Review change")
    await waitFor(() => expect(planned[1]?.input).toEqual({ name: "shop", repository: "https://github.com/acme/shop-deploy.git", auth: "none", knownHosts: "" }))
  })

  test.each<[string, Partial<M12Stack>, string, string, string]>([
    ["a new repository of a trusted stack", { trusted: true }, "Repository", "A new repository clears the stack's trust", "The next deploy is checked by the policy for untrusted stacks."],
    ["a new repository read with a token", { trusted: true, auth: "token", hostKey: undefined }, "Repository", "A new repository clears the stack's trust", "The next deploy is checked by the policy for untrusted stacks. A stored HTTPS user and token are cleared too."],
    ["another branch of a trusted stack", { trusted: true }, "Branch", "This clears the stack's trust", "The next deploy is checked by the policy for untrusted stacks."],
    ["a new repository of a stack not trusted", { auth: "token", hostKey: undefined }, "Repository", "A new repository clears the stored sign-in", "Its HTTPS user and token were given for the repository of before."],
  ])("%s warns of what it clears", async (_, over, label, title, text) => {
    const { user } = setup({ routes: one(over) })
    const dialog = await form(user)
    expect(within(dialog).queryByText(/clears/)).toBeNull()
    await user.type(within(dialog).getByLabelText(label), "x")
    expect(within(dialog).getByText(title)).toBeTruthy()
    expect(within(dialog).getByText(text)).toBeTruthy()
  })

  test.each([
    ["Check every (minutes)", "4", "Use 5 to 1440"],
    ["Wait for health (minutes)", "31", "Use 1 to 30"],
  ])("%s of %s is refused at its field, before any plan", async (label, value, text) => {
    const { user, planned } = setup()
    const field = within(await form(user)).getByLabelText(label)
    await user.clear(field)
    await user.type(field, value)
    expect(document.getElementById(field.getAttribute("aria-describedby")!)?.textContent).toBe(text)
    await press(user, "Review change")
    await waitFor(() => expect(document.activeElement).toBe(field))
    expect(planned).toEqual([])
  })

  test.each<[string, string, string]>([
    ["/repository", "stacks.url_refused", "Repository"],
    ["/composeFiles/1", "request.invalid_input", "Compose files, one a line"],
    ["/auth", "request.invalid_input", "Sign-in"],
  ])("what the host refuses at %s shows at its field", async (path, code, label) => {
    const { user } = setup({ routes: { [PLAN("edit")]: problem(400, code, "not like this", [{ path, message: "not like this" }]) } })
    const dialog = await form(user)
    await press(user, "Review change")
    const field = within(dialog).getByLabelText(label)
    await waitFor(() => expect(field.getAttribute("aria-invalid")).toBe("true"))
    expect(document.getElementById(field.getAttribute("aria-describedby")!)?.textContent).toBe("not like this")
    expect(document.activeElement).toBe(field)
  })
})

describe("a delete", () => {
  const form = async (user: User) => {
    await menu(user, "shop", "Delete")
    return screen.findByRole("dialog", { name: "Delete stack shop" })
  }
  const box = (dialog: HTMLElement, name: string) => within(dialog).getByRole("checkbox", { name })

  test("keeps the volumes and the data unless told otherwise, and asks the name", async () => {
    let stacks = stacksBehind
    const { user, planned } = setup({ routes: { [LIST]: () => ok({ stacks }) } })
    await form(user)
    await press(user, "Review change")
    const phrase = await screen.findByLabelText("Type shop to confirm")
    expect((screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(true)
    await user.type(phrase, "shop")
    stacks = []
    await press(user, "Delete")
    await toasted("shop deleted")
    expect(planned).toEqual([{ action: "stacks.stack.delete", input: { name: "shop" } }])
    await user.keyboard("{Escape}")
    await gone()
    expect(await screen.findByText("No stacks yet")).toBeTruthy()
  })

  test("says what is lost with the volumes and the data", async () => {
    const { user, planned } = setup()
    const dialog = await form(user)
    await user.click(box(dialog, "Also delete the volumes"))
    expect(within(dialog).getByText("Deleting the volumes cannot be undone")).toBeTruthy()
    await user.click(box(dialog, "Also delete the stack's data"))
    expect(within(dialog).getByText("Deleting the volumes and the data cannot be undone")).toBeTruthy()
    await press(user, "Review change")
    expect(await screen.findByText("Deleting the volumes and the data cannot be undone. The plan shows when each was last backed up.")).toBeTruthy()
    expect(planned).toEqual([{ action: "stacks.stack.delete", input: { name: "shop", deleteVolumes: true, deleteData: true } }])
  })

  test("without the containers nothing they use can go", async () => {
    const { user, planned } = setup()
    const dialog = await form(user)
    await user.click(box(dialog, "Also delete the volumes"))
    await user.click(box(dialog, "Stop and remove the containers"))
    for (const name of ["Also delete the volumes", "Also delete the stack's data"]) {
      expect(box(dialog, name).getAttribute("aria-checked")).toBe("false")
      expect((box(dialog, name) as HTMLButtonElement).disabled).toBe(true)
    }
    await press(user, "Review change")
    await waitFor(() => expect(planned).toEqual([{ action: "stacks.stack.delete", input: { name: "shop", removeContainers: false } }]))
  })
})

test("a deploy that somebody else started is said on the page, with its change", async () => {
  const running = makeChange("stacks.stack.deploy", null, { id: "other", hostId: "h1", state: "applying" })
  const ended = makeChange("stacks.stack.deploy", null, { id: "old", hostId: "h1" })
  setup({ routes: { "GET /api/v1/changes": { body: { changes: [running, ended] } } } })
  expect(await screen.findByText("A deploy is running")).toBeTruthy()
  expect(within(screen.getByRole("status", { name: "Changes started elsewhere" })).getAllByRole("link").map((a) => a.getAttribute("href"))).toEqual(["/changes/other"])
})
