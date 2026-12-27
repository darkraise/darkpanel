import { cleanup, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { afterEach, describe, expect, test, vi } from "vitest"
import { changeQueryKey } from "@/api/client"
import type { Change } from "@/api/types"
import { StepUpProvider } from "@/components/step-up-dialog"
import { deployKey, stackDetail, stacksDefault } from "@/modules/m12-fixtures"
import { makeChange, makeHost, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import StacksRoutes from "./routes"

const HOST = "POST /api/v1/hosts/h1/actions"
const ok = (output: unknown): StubResponse => ({ body: { output } })
const problem = (status: number, code: string, detail: string, errors?: { path: string; message: string }[]): StubResponse => ({ status, body: { type: "about:blank", title: detail, status, detail, code, errors } })

const HEAD = stackDetail.head
const SHORT = HEAD.slice(0, 7)
const SSH = "git@github.com:acme/blog.git"
const HTTPS = "https://gitlab.com/acme/blog.git"
const fetched = (result: string) => ok({ name: "blog", deployed: "", head: result === "ok" ? HEAD : "", commits: [], fetchedAt: "", result })

type User = ReturnType<typeof userEvent.setup>

let ids = 0

// setup renders the tab with one stack and a host that keeps what a create and
// a save of secrets give it. answers are those of the fetches, in turn.
function setup({ answers = [], end = "completed", routes = {} }: { answers?: StubHandler[]; end?: "completed" | "applying" | "failed"; routes?: Record<string, StubHandler> } = {}) {
  const planned: { action: string; input: Record<string, unknown> }[] = []
  const changes = new Map<string, Change>()
  const made: Record<string, unknown>[] = []
  let elevated = false
  const stubs: Record<string, StubHandler> = {}
  for (const verb of ["create", "edit", "set-secrets", "deploy"]) {
    const action = `stacks.stack.${verb}`
    stubs[`${HOST}/${action}/v1/plan`] = (c) => {
      if (verb === "set-secrets" && !elevated) return problem(403, "auth.step_up_required", "enter an authenticator code to continue")
      const { input } = c.body as { input: Record<string, unknown> }
      planned.push({ action, input })
      return { body: makePlan(action, { hostId: "h1" }) }
    }
    stubs[`${HOST}/${action}/v1/apply`] = () => {
      const { input } = planned[planned.length - 1]!
      if (verb === "create") made.push({ ...stackDetail, ...input, deployed: "", head: "", behind: null, running: 0, containers: 0, fetchResult: "", auto: null, commits: [], deploys: [], envNames: [], credentials: false, hostKey: "Host key trusted on first use", publicKey: input.auth === "key" ? deployKey.publicKey : undefined })
      if (verb === "set-secrets") Object.assign(made[0]!, { envNames: Object.keys((input.env as object | undefined) ?? {}), credentials: input.httpsToken !== undefined })
      if (verb === "edit") Object.assign(made[0]!, input)
      const id = `f${++ids}`
      changes.set(id, makeChange(action, null, { id, hostId: "h1", class: "compensable", state: "applying" }))
      return { status: 202, body: changes.get(id) }
    }
  }
  // The ids go on from test to test, since a change's end is told once.
  for (let i = ids + 1; i <= ids + 4; i++) {
    stubs[`GET /api/v1/changes/f${i}`] = () => ({ body: { ...changes.get(`f${i}`)!, state: end, error: end === "failed" ? { code: "unavailable", message: "git could not be installed" } : null } })
  }
  const calls = stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost()] }),
    "GET /api/v1/hosts/h1/modules/stacks/availability": { body: { module: "stacks", available: true, reason: null, actions: [] } },
    "POST /api/v1/auth/step-up": () => {
      elevated = true
      return { status: 204 }
    },
    [`${HOST}/stacks.stack.list/v1/read`]: () => ok({ stacks: [stacksDefault[0]!, ...made] }),
    [`${HOST}/stacks.stack.get/v1/read`]: () => ok(made[0] ?? stackDetail),
    [`${HOST}/stacks.stack.fetch/v1/read`]: (c) => {
      const answer = answers.shift()!
      return typeof answer === "function" ? answer(c) : answer
    },
    ...stubs,
    ...routes,
  })
  const ui = (
    <StepUpProvider>
      <StacksRoutes hostId="h1" />
      <Toaster />
    </StepUpProvider>
  )
  const { client } = renderWithProviders(ui, { hostScope: "admin" })
  const finish = (state: Change["state"]) => {
    end = state as typeof end
    return client.invalidateQueries({ queryKey: changeQueryKey(`f${ids}`) })
  }
  const fetches = () => calls.filter((c) => c.path.includes("stack.fetch")).length
  return { user: userEvent.setup(), planned, client, finish, fetches }
}

async function press(user: User, name: string) {
  const button = await screen.findByRole("button", { name })
  await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false))
  await user.click(button)
}

const dialog = (name: string) => screen.findByRole("dialog", { name })
const gone = () => waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
const toasted = (title: string) => waitFor(() => expect([...document.querySelectorAll(".dr-toast-title")].map((t) => t.textContent)).toContain(title))

async function fill(user: User, repository: string, name = "blog") {
  await press(user, "Add stack")
  const form = await dialog("Add a stack on web-1")
  await user.type(within(form).getByLabelText("Name"), name)
  await user.type(within(form).getByLabelText("Repository"), repository)
  return form
}

// add makes the stack and leaves the flow at its secrets.
async function add(user: User, repository: string, signIn?: string) {
  const form = await fill(user, repository)
  if (signIn !== undefined) {
    await user.click(within(form).getByRole("combobox", { name: "Sign-in" }))
    await user.click(await screen.findByRole("option", { name: signIn }))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("combobox", { name: "Sign-in" })))
  }
  await press(user, "Review change")
  await press(user, "Apply")
  return dialog("Stack secrets")
}

async function code(user: User) {
  await user.type(await screen.findByLabelText("Authenticator code"), "123456")
  await press(user, "Verify")
}

afterEach(() => {
  toast.dismiss()
  vi.unstubAllGlobals()
})

describe("the repository of a new stack", () => {
  test("sends the fields, and the sign-in follows the URL", async () => {
    const { user, planned } = setup()
    const form = await fill(user, HTTPS)
    const signIn = within(form).getByRole("combobox", { name: "Sign-in" })
    expect(signIn.textContent).toBe("None (public repository)")
    expect(within(form).queryByLabelText("Host key line (optional)")).toBeNull()
    await user.clear(within(form).getByLabelText("Repository"))
    await user.type(within(form).getByLabelText("Repository"), SSH)
    expect(signIn.textContent).toBe("Deploy key (SSH)")
    await user.type(within(form).getByLabelText("Host key line (optional)"), "github.com ssh-ed25519 AAAA")
    await user.type(within(form).getByLabelText("Directory (optional)"), "deploy")
    await user.type(within(form).getByLabelText("Compose files, one a line"), "\ncompose.prod.yaml")
    await user.click(within(form).getByRole("switch", { name: "Deploy new commits automatically" }))
    await press(user, "Review change")
    expect(await dialog("Add stack blog")).toBeTruthy()
    expect(planned).toEqual([
      {
        action: "stacks.stack.create",
        input: { name: "blog", repository: SSH, branch: "main", subdirectory: "deploy", composeFiles: ["compose.yaml", "compose.prod.yaml"], auth: "key", knownHosts: "github.com ssh-ed25519 AAAA", pollMinutes: 15, healthWaitMinutes: 3, autoDeploy: true },
      },
    ])
  })

  test("says at the fields what is missing, before any plan", async () => {
    const { user, planned } = setup()
    await press(user, "Add stack")
    const form = await dialog("Add a stack on web-1")
    for (const label of ["Branch", "Compose files, one a line", "Wait for health (minutes)"]) await user.clear(within(form).getByLabelText(label))
    await press(user, "Review change")
    for (const [label, text] of [
      ["Name", "Enter a name"],
      ["Repository", "Enter a repository"],
      ["Branch", "Enter a branch"],
      ["Compose files, one a line", "Enter at least one Compose file"],
      ["Wait for health (minutes)", "Use 1 to 30"],
    ] as const) {
      const field = within(form).getByLabelText(label)
      expect(document.getElementById(field.getAttribute("aria-describedby")!)?.textContent).toBe(text)
    }
    await waitFor(() => expect(document.activeElement).toBe(within(form).getByLabelText("Name")))
    await user.type(within(form).getByLabelText("Name"), "shop")
    expect(within(form).getByText("shop already exists")).toBeTruthy()
    expect(planned).toEqual([])
  })

  test("shows what the host refuses, at its field when it names one", async () => {
    const taken = "the name blog is taken: 2 volumes on this host carry that Compose project's label"
    let answer = problem(422, "stacks.url_refused", "no", [{ path: "/repository", message: "the repository URL names no repository path" }])
    const { user } = setup({ routes: { [`${HOST}/stacks.stack.create/v1/plan`]: () => answer } })
    const form = await fill(user, "https://gitlab.com")
    await press(user, "Review change")
    const field = within(form).getByLabelText("Repository")
    await waitFor(() => expect(document.activeElement).toBe(field))
    expect(document.getElementById(field.getAttribute("aria-describedby")!)?.textContent).toBe("the repository URL names no repository path")
    answer = problem(409, "stacks.name_taken", taken)
    await press(user, "Review change")
    expect((await within(form).findByRole("alert")).textContent).toBe(taken)
  })

  test("a create that fails leads back to what was typed", async () => {
    const { user } = setup({ end: "failed" })
    await fill(user, SSH)
    await press(user, "Review change")
    await press(user, "Apply")
    expect(await screen.findByText("git could not be installed")).toBeTruthy()
    await user.keyboard("{Escape}")
    const form = await dialog("Add a stack on web-1")
    expect((within(form).getByLabelText("Repository") as HTMLInputElement).value).toBe(SSH)
  })

  test("a create left while it runs ends the flow, and its end is told", async () => {
    const { user, finish } = setup({ end: "applying" })
    await fill(user, SSH)
    await press(user, "Review change")
    await press(user, "Apply")
    await screen.findByRole("link", { name: "View change" })
    await user.keyboard("{Escape}")
    await gone()
    await toasted("Still running: Add stack blog")
    await finish("completed")
    await toasted("blog added")
    expect(screen.queryByRole("dialog")).toBeNull()
  })
})

describe("the way to the first deploy", () => {
  test("over SSH: the secrets, then the key until the Git host takes it, then the deploy", async () => {
    const { user, planned, client, fetches } = setup({ answers: [fetched("auth_failed"), fetched("ok")] })
    const secrets = await add(user, SSH)
    expect(within(secrets).queryByLabelText("HTTPS token")).toBeNull()
    await user.type(within(secrets).getByLabelText("Variable 1 name"), "DATABASE_URL")
    await user.type(within(secrets).getByLabelText("Variable 1 value"), "hunter2-value")
    expect((within(secrets).getByLabelText("Variable 1 value") as HTMLInputElement).type).toBe("password")
    await press(user, "Review change")
    await code(user)
    await dialog("Save the secrets of blog")
    // Only the plan's request carried the value.
    expect(JSON.stringify(client.getQueryCache().getAll().map((q) => [q.queryKey, q.state.data]))).not.toContain("hunter2-value")
    await press(user, "Apply")

    const access = await dialog("Add this deploy key to the Git host")
    expect((await within(access).findByLabelText<HTMLInputElement>("Deploy key")).value).toBe(deployKey.publicKey)
    expect(within(access).getByText("Host key trusted on first use")).toBeTruthy()
    expect(fetches()).toBe(0)
    await press(user, "Check now")
    expect(await within(access).findByText("github.com did not accept the key yet.")).toBeTruthy()
    const again = within(access).getByRole("button", { name: "Try again" })
    expect(document.activeElement).toBe(again)
    await user.click(again)

    expect(await dialog(`Deploy blog at ${SHORT}`)).toBeTruthy()
    await press(user, "Apply")
    await screen.findByTestId("change-done")
    await user.keyboard("{Escape}")
    await gone()
    expect(planned.slice(1)).toEqual([
      { action: "stacks.stack.set-secrets", input: { name: "blog", env: { DATABASE_URL: "hunter2-value" } } },
      { action: "stacks.stack.deploy", input: { name: "blog", commit: HEAD } },
    ])
  })

  test("with a token: it has to be given, and a refused one can be typed again", async () => {
    const { user, planned, fetches } = setup({ answers: [fetched("auth_failed"), fetched("ok")] })
    const secrets = await add(user, HTTPS, "HTTPS user and token")
    expect(within(secrets).queryByRole("button", { name: "Skip" })).toBeNull()
    await press(user, "Review change")
    expect(within(secrets).getByText("Enter the user")).toBeTruthy()
    expect(within(secrets).getByText("Enter the token")).toBeTruthy()
    await user.type(within(secrets).getByLabelText("HTTPS user"), "deploy")
    await user.type(within(secrets).getByLabelText("HTTPS token"), "wrong")
    await press(user, "Review change")
    await code(user)
    await press(user, "Apply")

    // Nothing is left to do before the fetch, so it starts by itself.
    const access = await dialog("First fetch of blog")
    expect(await within(access).findByText("gitlab.com did not accept the user and token.")).toBeTruthy()
    expect(fetches()).toBe(1)
    await press(user, "Back")
    const again = await dialog("Stack secrets")
    expect(await within(again).findByText("A user and token are stored and stay unless you type others.")).toBeTruthy()
    await user.type(within(again).getByLabelText("HTTPS user"), "deploy")
    await user.type(within(again).getByLabelText("HTTPS token"), "right")
    await press(user, "Review change")
    await press(user, "Apply")
    expect(await dialog(`Deploy blog at ${SHORT}`)).toBeTruthy()
    expect(planned.filter((p) => p.action === "stacks.stack.set-secrets").map((p) => p.input)).toEqual([
      { name: "blog", httpsUser: "deploy", httpsToken: "wrong" },
      { name: "blog", httpsUser: "deploy", httpsToken: "right" },
    ])
  })

  test("without a sign-in: the secrets can be skipped", async () => {
    const { user, planned } = setup({ answers: [fetched("ok")] })
    const secrets = await add(user, HTTPS)
    await press(user, "Review change")
    expect(within(secrets).getByRole("alert").textContent).toBe("Enter a value, or skip this step.")
    await press(user, "Skip")
    expect(await dialog(`Deploy blog at ${SHORT}`)).toBeTruthy()
    expect(planned.map((p) => p.action)).toEqual(["stacks.stack.create", "stacks.stack.deploy"])
  })

  test.each<[string, StubHandler, string, string]>([
    ["the fetch's code", fetched("unreachable"), "Unreachable", "The repository or its branch could not be read from this host."],
    ["another fetch that runs", fetched(""), "Another fetch is running", "Try again when it has ended."],
    ["a refusal of the host", problem(409, "stacks.ssh_missing", "the host has no /usr/bin/ssh"), "Couldn't fetch blog", "the host has no /usr/bin/ssh"],
  ])("a first fetch that fails says why (%s), and the rest can wait", async (_, answer, title, text) => {
    const { user } = setup({ answers: [answer] })
    await add(user, HTTPS)
    await press(user, "Skip")
    const alert = await within(await dialog("First fetch of blog")).findByRole("alert")
    expect(alert.textContent).toBe(title + text)
    await press(user, "Later")
    await gone()
    await toasted("blog added")
    expect(await screen.findByRole("row", { name: /^blog/ })).toBeTruthy()
  })

  test("an address that cannot be read is corrected where it failed, and read again", async () => {
    const { user, planned, fetches } = setup({ answers: [fetched("unreachable"), fetched("ok")] })
    await add(user, HTTPS)
    await press(user, "Skip")
    await press(user, "Edit repository")
    let form = await dialog("Edit stack blog")
    await press(user, "Cancel")
    expect(await dialog("First fetch of blog"), "leaving the form leads back").toBeTruthy()
    expect(fetches()).toBe(1)
    await press(user, "Check now")
    expect(await dialog(`Deploy blog at ${SHORT}`)).toBeTruthy()
    expect(planned.map((p) => p.action)).toEqual(["stacks.stack.create", "stacks.stack.deploy"])
    cleanup()

    const again = setup({ answers: [fetched("unreachable"), fetched("ok")] })
    await add(again.user, HTTPS)
    await press(again.user, "Skip")
    await press(again.user, "Edit repository")
    form = await dialog("Edit stack blog")
    const address = within(form).getByLabelText("Repository")
    await again.user.clear(address)
    await again.user.type(address, "https://gitlab.com/acme/site.git")
    await press(again.user, "Review change")
    await press(again.user, "Apply")
    expect(await dialog(`Deploy blog at ${SHORT}`)).toBeTruthy()
    expect(again.planned.slice(1)).toEqual([
      { action: "stacks.stack.edit", input: { name: "blog", repository: "https://gitlab.com/acme/site.git" } },
      { action: "stacks.stack.deploy", input: { name: "blog", commit: HEAD } },
    ])
  })

  test("a fetch that ends after Back leads nowhere", async () => {
    let end: (r: StubResponse) => void = () => {}
    const { user } = setup({ answers: [() => new Promise((resolve) => (end = resolve))] })
    const secrets = await add(user, HTTPS, "HTTPS user and token")
    await user.type(within(secrets).getByLabelText("HTTPS user"), "deploy")
    await user.type(within(secrets).getByLabelText("HTTPS token"), "t")
    await press(user, "Review change")
    await code(user)
    await press(user, "Apply")
    const access = await dialog("First fetch of blog")
    expect(within(access).getByRole("status", { name: "Fetch progress" }).textContent).toBe("Reading branch main from gitlab.com.A large repository can take a few minutes.")
    expect(within(access).getByRole("button", { name: "Fetching" }).getAttribute("aria-disabled")).toBe("true")
    await press(user, "Back")
    await dialog("Stack secrets")
    end(fetched("ok"))
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(await dialog("Stack secrets")).toBeTruthy()
  })
})
