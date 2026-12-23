import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, test } from "vitest"
import { imagesRefused, registryPlans, signInRefusals, signInsDefault } from "@/modules/m12-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { dkContainer } from "./fixtures"
import DockerRoutes from "./routes"

const HOST = "/api/v1/hosts/h1"
const LIST = `POST ${HOST}/actions/docker.registry.list/v1/read`
const plan = (action: string) => `POST ${HOST}/actions/docker.registry.${action}/v1/plan`
const problem = (status: number, code: string, detail: string, errors: object[] = []): StubHandler => ({ status, body: { type: "about:blank", title: detail, status, detail, code, errors } })
const { code, detail, errors } = signInRefusals.password

const press = async (name: string) => userEvent.setup().click(await screen.findByRole("button", { name }))
async function send() {
  const user = userEvent.setup()
  await press("Sign in to a registry")
  await user.type(await screen.findByLabelText("Registry"), "ghcr.io")
  await user.type(screen.getByLabelText("User"), "acme-bot")
  await user.type(screen.getByLabelText("Password or token"), "ghp_secret{Enter}")
}

const states: [string, Record<string, StubHandler>, () => Promise<unknown>, tab?: string][] = [
  ["every sign-in", {}, () => screen.findByRole("table", { name: "Registry sign-ins" })],
  ["no sign-in", { [LIST]: { body: { output: { registries: [] } } } }, () => screen.findByText("No registry sign-ins")],
  ["the read error", { [LIST]: problem(500, "internal", "boom") }, () => screen.findByRole("alert")],
  ["an agent that is too old", { [LIST]: problem(409, "module.unavailable", "agent schema unknown") }, () => screen.findByText("Agent too old")],
  ["the empty form refused", {}, async () => {
    await press("Sign in to a registry")
    await press("Review change")
    await screen.findByText("Name the registry")
  }],
  ["the form while the registry is asked", { [plan("login")]: () => new Promise(() => {}) }, async () => {
    await send()
    await screen.findByText("Asking ghcr.io, up to 15 s")
  }],
  ["a refused password", { [plan("login")]: problem(422, code, detail, errors) }, async () => {
    await send()
    await screen.findByText(detail)
  }],
  ["the form of a replacement", {}, async () => {
    await press("Replace the sign-in to registry.gitlab.com")
    await screen.findByRole("dialog", { name: "Replace the sign-in to registry.gitlab.com" })
  }],
  ["the review of a sign-in", {}, async () => {
    await send()
    await screen.findByLabelText("Planned changes")
  }],
  ["the review of a removal", {}, async () => {
    await press("Remove the sign-in to Docker Hub")
    await screen.findByLabelText("Type ghcr.io to confirm")
  }],
  ["the offers beside images", {}, () => screen.findByRole("button", { name: "Replace the sign-in to Docker Hub" }), "containers"],
]

describe("no axe violations in any state of the registry sign-ins", () => {
  test.each(states)("%s", async (_name, routes, reach, tab = "registries") => {
    stubFetch({
      [`GET ${HOST}/resources/docker/containers`]: { body: { containers: imagesRefused.containers.map((c) => dkContainer({ id: c.name, name: c.name, image: c.ref, project: c.project })) } },
      [`GET ${HOST}/modules/docker/availability`]: { body: { module: "docker", available: true, reason: null, actions: [] } },
      [`POST ${HOST}/actions/docker.images.updates/v1/read`]: { body: { output: imagesRefused } },
      [LIST]: { body: { output: { registries: signInsDefault } } },
      [plan("login")]: { body: registryPlans.first },
      [plan("logout")]: { body: registryPlans.signOut },
      ...routes,
    })
    const { container } = renderWithProviders(<DockerRoutes hostId="h1" />, { path: `/?tab=${tab}` })
    await reach()
    await waitFor(() => expectNoAxeViolations(container))
    for (const dialog of document.querySelectorAll("[role=dialog]")) await expectNoAxeViolations(dialog)
  }, 20_000)
})
