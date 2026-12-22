import { useState } from "react"
import { screen, waitFor, within } from "@testing-library/react"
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
const ACTIONS = ["deploy", "update", "trust", "untrust", "edit", "delete"].map((verb) => `stacks.stack.${verb}`)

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

// Hosts keeps the tab mounted when the host changes, as the host page does.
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
      if (action === "stacks.stack.trust" && !elevated) return problem(403, "auth.step_up_required", "enter an authenticator code to continue")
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
  return { calls, planned, finish, user: userEvent.setup() }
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
    expect(screen.queryByRole("button", { name: "Add stack" })).toBeNull()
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

  test("a failed read has Retry", async () => {
    let fail = true
    const { user } = setup({ routes: { [LIST]: () => (fail ? problem(503, "unavailable", "the host is offline") : ok({ stacks: stacksDefault })) } })
    expect(await screen.findByText("Couldn't load the stacks: the host is offline")).toBeTruthy()
    fail = false
    await press(user, "Retry")
    expect(await screen.findByRole("table", { name: "Stacks" })).toBeTruthy()
  })

  test("with none, it says what a stack is", async () => {
    setup({ routes: { [LIST]: ok({ stacks: [] }) } })
    expect(await screen.findByText("No stacks yet")).toBeTruthy()
    expect(screen.queryByRole("table")).toBeNull()
  })
})

describe("roles", () => {
  test("a viewer reads everything but the key and is offered no action", async () => {
    const { user } = setup({ scope: "read", session: memberSession() })
    await screen.findByRole("table", { name: "Stacks" })
    expect(screen.queryByRole("button", { name: /^Actions/ })).toBeNull()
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

  test("Escape closes a dialog above the sheet and leaves the sheet", async () => {
    const { user } = setup()
    await openSheet(user)
    for (const [button, dialog] of [["Edit", "Edit stack shop"], ["Update", "Update shop"], ["Trust", "Trust stack shop"]] as const) {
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
    expect((screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement).disabled).toBe(true)
    await user.type(phrase, "shop")
    stacks = []
    await press(user, "Apply")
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
    expect(within(dialog).getByText("The volumes cannot be restored")).toBeTruthy()
    await user.click(box(dialog, "Also delete the data directory"))
    expect(within(dialog).getByText("The volumes and the data directory cannot be restored")).toBeTruthy()
    await press(user, "Review change")
    expect(await screen.findByText("The volumes and the data directory cannot be restored. The plan shows when each was last backed up.")).toBeTruthy()
    expect(planned).toEqual([{ action: "stacks.stack.delete", input: { name: "shop", deleteVolumes: true, deleteData: true } }])
  })

  test("without the containers nothing they use can go", async () => {
    const { user, planned } = setup()
    const dialog = await form(user)
    await user.click(box(dialog, "Also delete the volumes"))
    await user.click(box(dialog, "Stop and remove the containers"))
    for (const name of ["Also delete the volumes", "Also delete the data directory"]) {
      expect(box(dialog, name).getAttribute("aria-checked")).toBe("false")
      expect((box(dialog, name) as HTMLButtonElement).disabled).toBe(true)
    }
    await press(user, "Review change")
    await waitFor(() => expect(planned).toEqual([{ action: "stacks.stack.delete", input: { name: "shop", removeContainers: false } }]))
  })
})
