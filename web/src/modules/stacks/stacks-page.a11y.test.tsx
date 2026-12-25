import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { restrictedRefusal, stackDetail, stackDetailWorst, stacksDefault, stacksWorst } from "@/modules/m12-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { makeChange, makeHost, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { DockerMissing } from "./docker-missing"
import StacksRoutes from "./routes"

const BASE = "POST /api/v1/hosts/h1/actions"
const THEMES = ["light", "dark"] as const
const ok = (output: unknown): StubResponse => ({ body: { output } })
const hang: StubHandler = () => new Promise(() => {})
const broken: StubHandler = { status: 500, body: { code: "internal", detail: "boom", status: 500 } }
const LIST = `${BASE}/stacks.stack.list/v1/read`
const GET = `${BASE}/stacks.stack.get/v1/read`
const DEPLOY = `${BASE}/stacks.stack.deploy/v1`
const FETCH = `${BASE}/stacks.stack.fetch/v1/read`

const DOCKER_OFF = { "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost({ modules: [{ id: "docker", version: 1, enabled: false, available: true, reason: null, checkedAt: null }] })] }) }
const running = makeChange("stacks.stack.deploy", null, { hostId: "h1", class: "compensable", state: "applying" })
const DEPLOYS: Record<string, StubHandler> = {
  [`${DEPLOY}/plan`]: { body: makePlan("stacks.stack.deploy", { hostId: "h1" }) },
  [`${DEPLOY}/apply`]: { status: 202, body: running },
  "GET /api/v1/changes/c1": { body: running },
}
const REFUSED: Record<string, StubHandler> = { [`${DEPLOY}/plan`]: { status: 422, body: { status: 422, detail: "refused", ...restrictedRefusal } } }
const done = (action: string) => {
  const change = makeChange(action, null, { id: `a11y-${action}`, hostId: "h1", class: "compensable", state: "completed" })
  return {
    [`${BASE}/${action}/v1/plan`]: { body: makePlan(action, { hostId: "h1" }) },
    [`${BASE}/${action}/v1/apply`]: { status: 202, body: change },
    [`GET /api/v1/changes/${change.id}`]: { body: change },
  }
}
const CREATE = done("stacks.stack.create")
const TOKEN = { [GET]: ok({ ...stackDetail, auth: "token", hostKey: undefined, credentials: true }) }
// Never deployed, and its key is not accepted yet.
const NEW = { ...stackDetail, deployed: "", head: "", behind: null, fetchResult: "auth_failed", commits: [], deploys: [], hostKeyFingerprint: undefined, envNames: [], auto: null }

async function press(name: string) {
  const button = await screen.findByRole("button", { name })
  await waitFor(() => {
    if (button.hasAttribute("disabled")) throw new Error(`${name} is disabled`)
  })
  await userEvent.setup().click(button)
}

async function menu(of: string, item: string) {
  await press(`Actions for ${of}`)
  await userEvent.setup().click(await screen.findByRole("menuitem", { name: item }))
}

// add makes the stack blog and leaves the flow at its secrets.
async function add(repository: string) {
  await press("Add stack")
  const user = userEvent.setup()
  await user.type(await screen.findByLabelText("Name"), "blog")
  await user.type(screen.getByLabelText("Repository"), repository)
  await press("Review change")
  await press("Apply")
  await screen.findByRole("dialog", { name: "Stack secrets" })
}

async function sheet() {
  await press("shop")
  await screen.findByText("Repository access")
}

// Each state: the answers that differ, the caller's scope and how to reach it.
const states: [string, Record<string, StubHandler>, Scope, () => Promise<unknown>][] = [
  ["loading", { [LIST]: hang }, "admin", () => screen.findByRole("status", { name: "Loading the stacks" })],
  ["error", { [LIST]: broken }, "admin", () => screen.findByText(/Couldn't load the stacks/)],
  ["empty", { [LIST]: ok({ stacks: [] }) }, "admin", () => screen.findByText("No stacks yet")],
  ["default", {}, "admin", () => screen.findByText("Trusted with root")],
  ["automatic updates that wait", DOCKER_OFF, "admin", () => screen.findByText("Automatic image updates wait: the Docker module is off")],
  ["viewer", {}, "read", () => screen.findByRole("table", { name: "Stacks" })],
  ["operator", {}, "operate", () => screen.findByRole("table", { name: "Stacks" })],
  ["worst case", { [LIST]: ok({ stacks: stacksWorst }) }, "admin", () => screen.findAllByText("Fetch failed")],
  ["sheet", {}, "admin", sheet],
  ["sheet of a viewer", {}, "read", sheet],
  ["sheet, worst case", { [GET]: ok(stackDetailWorst) }, "admin", async () => {
    await sheet()
    await press("Show more")
  }],
  ["sheet of a stack never deployed", { [GET]: ok(NEW) }, "admin", async () => {
    await sheet()
    await screen.findByText("Sign-in refused")
  }],
  ["sheet loading", { [GET]: hang }, "admin", async () => {
    await press("shop")
    await screen.findByRole("status", { name: "Loading the stack" })
  }],
  ["sheet error", { [GET]: broken }, "admin", async () => {
    await press("shop")
    await screen.findByText(/Couldn't load the stack:/)
  }],
  ["a deploy that runs", DEPLOYS, "admin", async () => {
    await sheet()
    await press("Deploy")
    await press("Apply")
    await screen.findByText(/^Deploying: waits/)
  }],
  ["refused by the policy", REFUSED, "admin", async () => {
    await sheet()
    await press("Deploy")
    await screen.findByRole("table", { name: "Refused keys" })
  }],
  ["add a stack, with errors", {}, "admin", async () => {
    await press("Add stack")
    await userEvent.setup().click(await screen.findByRole("switch", { name: "Deploy new commits automatically" }))
    await press("Review change")
    await screen.findByText("Enter a repository")
  }],
  ["add a stack, its secrets with errors", CREATE, "admin", async () => {
    await add("git@github.com:acme/blog.git")
    await userEvent.setup().type(screen.getByLabelText("Variable 1 name"), "9")
    await press("Review change")
    await screen.findByText("Enter a value")
  }],
  ["add a stack, its key refused", { ...CREATE, [FETCH]: ok({ result: "auth_failed", deployed: "", head: "", commits: [] }) }, "admin", async () => {
    await add("git@github.com:acme/blog.git")
    await press("Skip")
    await screen.findByLabelText("Deploy key")
    await press("Check now")
    await screen.findByText("github.com did not accept the key yet.")
  }],
  ["add a stack, its first fetch running", { ...CREATE, [FETCH]: hang }, "admin", async () => {
    await add("https://github.com/acme/blog.git")
    await press("Skip")
    await screen.findByRole("button", { name: "Fetching" })
  }],
  ["edit secrets", TOKEN, "admin", async () => {
    await menu("shop", "Edit secrets")
    await press("Remove SMTP_PASSWORD")
    await screen.findByText("Removed when you save")
  }],
  ["edit secrets, loading", { [GET]: hang }, "admin", async () => {
    await menu("shop", "Edit secrets")
    await screen.findByRole("status", { name: "Loading the secrets" })
  }],
  ["rotate the key", {}, "admin", async () => {
    await menu("shop", "Rotate key")
    await screen.findByRole("dialog", { name: "Rotate the deploy key of shop" })
  }],
  ["trust", {}, "admin", async () => {
    await menu("shop", "Trust")
    await screen.findByRole("dialog", { name: "Trust stack shop" })
  }],
  ["edit with errors", {}, "admin", async () => {
    await menu("traefik", "Edit")
    const user = userEvent.setup()
    await user.type(await screen.findByLabelText("Repository"), "x")
    await user.clear(screen.getByLabelText("Check every (minutes)"))
    await press("Review change")
    await screen.findByText("Use 5 to 1440")
  }],
  ["delete with the volumes", {}, "admin", async () => {
    await menu("shop", "Delete")
    await userEvent.setup().click(await screen.findByRole("checkbox", { name: "Also delete the volumes" }))
    await screen.findByText("Deleting the volumes cannot be undone")
  }],
]

afterEach(() => {
  document.documentElement.classList.remove("dark")
  vi.unstubAllGlobals()
})

describe("no axe violations in any state", () => {
  for (const theme of THEMES) {
    test.each(states)(`%s (${theme})`, async (_name, routes, scope, reach) => {
      document.documentElement.classList.toggle("dark", theme === "dark")
      stubFetch({
        "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost()] }),
        "POST /api/v1/actions/core.user.directory/v1/read": ok({ users: [] }),
        "GET /api/v1/hosts/h1/modules/stacks/availability": { body: { module: "stacks", available: true, reason: null, actions: [] } },
        [LIST]: ok({ stacks: stacksDefault }),
        [GET]: ok(stackDetail),
        ...routes,
      })
      const { container } = renderWithProviders(<StacksRoutes hostId="h1" />, { hostScope: scope })
      await reach()
      await expectNoAxeViolations(container)
      for (const dialog of document.querySelectorAll("[role=dialog]")) await expectNoAxeViolations(dialog)
    }, 20_000)

    test(`Docker missing (${theme})`, async () => {
      document.documentElement.classList.toggle("dark", theme === "dark")
      const { container } = renderWithProviders(<DockerMissing reason="Install Docker to use stacks: the Docker Engine does not answer" />)
      await screen.findByRole("button", { name: "Why Docker is unavailable" })
      await expectNoAxeViolations(container)
    })
  }
})
