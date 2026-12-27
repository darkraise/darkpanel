import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { imagesCurrent, imagesEvery, imagesNeverChecked } from "@/modules/m12-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { makePlan, renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { dkContainer, dkProject } from "./fixtures"
import DockerRoutes from "./routes"

const HOST = "/api/v1/hosts/h1"
const READ = `POST ${HOST}/actions/docker.images.updates/v1/read`
const hang: StubHandler = () => new Promise(() => {})
const broken: StubHandler = { status: 500, body: { code: "internal", detail: "boom", status: 500 } }

const press = async (role: "button" | "tab", name: string) => userEvent.setup().click(await screen.findByRole(role, { name }))

const states: [string, Record<string, StubHandler>, Scope, () => Promise<unknown>][] = [
  ["loading", { [READ]: hang }, "admin", () => screen.findByLabelText("Loading the image updates")],
  ["the read error", { [READ]: broken }, "admin", () => screen.findByRole("alert")],
  ["never checked", { [READ]: { body: { output: imagesNeverChecked } } }, "admin", () => screen.findByText("Not checked yet")],
  ["checking", { [`POST ${HOST}/actions/docker.images.check/v1/read`]: hang }, "admin", async () => {
    await press("button", "Check now")
    await screen.findByText("Checking, up to 5 min")
  }],
  ["every state", {}, "admin", () => screen.findByText("Unknown: rate limited")],
  ["a filter without a match", { [READ]: { body: { output: imagesCurrent } } }, "admin", async () => {
    await press("tab", "Unknown or not found")
    await screen.findByText("Every image could be checked")
  }],
  ["the projects", {}, "admin", async () => {
    await press("tab", "Projects")
    await screen.findByText("Last attempt failed")
  }],
  ["the projects of a viewer", {}, "read", async () => {
    await press("tab", "Projects")
    await screen.findByText("Last attempt failed")
  }],
  ["a window that is too short", {}, "admin", async () => {
    await press("tab", "Projects")
    await press("button", "Change automatic updates of shop")
    const user = userEvent.setup()
    await user.clear(await screen.findByLabelText("To"))
    await user.type(screen.getByLabelText("To"), "03:30")
    await screen.findByText("The window is at least 1 hour long")
  }],
  ["an update's plan", {}, "operate", async () => {
    await press("tab", "Projects")
    await press("button", "Update shop")
    await screen.findByLabelText("Planned changes")
  }],
]

afterEach(() => {
  document.documentElement.classList.remove("dark")
  vi.unstubAllGlobals()
})

describe("no axe violations in any state of the image updates", () => {
  for (const theme of ["light", "dark"] as const) {
    test.each(states)(`%s (${theme})`, async (_name, routes, scope, reach) => {
      document.documentElement.classList.toggle("dark", theme === "dark")
      stubFetch({
        [`GET ${HOST}/resources/docker/containers`]: { body: { containers: imagesEvery.containers.map((c) => dkContainer({ id: c.name, name: c.name, image: c.ref, project: c.project })) } },
        [`GET ${HOST}/resources/docker/projects`]: { body: { projects: imagesEvery.projects.map((p) => dkProject({ name: p.project })) } },
        [`GET ${HOST}/modules/stacks/availability`]: { body: { module: "stacks", available: true, reason: null, actions: [] } },
        [`POST ${HOST}/actions/stacks.stack.update/v1/plan`]: { body: makePlan("stacks.stack.update", { hostId: "h1" }) },
        [READ]: { body: { output: imagesEvery } },
        ...routes,
      })
      const { container } = renderWithProviders(<DockerRoutes hostId="h1" />, { hostScope: scope })
      await reach()
      await waitFor(() => expectNoAxeViolations(container))
      for (const dialog of document.querySelectorAll("[role=dialog]")) await expectNoAxeViolations(dialog)
    }, 20_000)
  }
})
