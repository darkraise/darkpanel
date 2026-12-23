import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { instanceCreated, instanceDetail, instanceDetailMarked, instanceDetailWorst, instancesDefault, instancesUnhealthy, instancesWorst, superuserPassword } from "@/modules/m12-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { makeChange, makeHost, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { DockerMissing } from "./docker-missing"
import DatabasesRoutes from "./routes"

const BASE = "POST /api/v1/hosts/h1/actions"
const THEMES = ["light", "dark"] as const
const ok = (output: unknown): StubResponse => ({ body: { output } })
const hang: StubHandler = () => new Promise(() => {})
const broken: StubHandler = { status: 500, body: { code: "internal", detail: "boom", status: 500 } }
const LIST = `${BASE}/databases.instance.list/v1/read`
const GET = `${BASE}/databases.instance.get/v1/read`
const STOPPED = { [LIST]: ok({ ...instancesDefault, instances: instancesUnhealthy }) }
const DOCKER_OFF = { "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost({ modules: [{ id: "docker", version: 1, enabled: false, available: true, reason: null, checkedAt: null }] })] }) }
const WAITS = "Automatic image updates wait: the Docker module is off"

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

async function sheet(name = "shop-db") {
  await press(name)
  await screen.findByRole("table", { name: "Users" })
}

// create adds an instance whose password read answers output.
function createRoutes(output: StubHandler): Record<string, StubHandler> {
  const change = makeChange("databases.instance.create", null, { hostId: "h1" })
  return {
    [`${BASE}/databases.instance.create/v1/plan`]: { body: makePlan("databases.instance.create", { hostId: "h1" }) },
    [`${BASE}/databases.instance.create/v1/apply`]: { status: 202, body: { ...change, state: "applying" } },
    "GET /api/v1/changes/c1": { body: change },
    "POST /api/v1/changes/c1/output": output,
  }
}

async function created() {
  const user = userEvent.setup()
  await press("Add database instance")
  for (const label of ["Name", "First database", "Its owner"]) await user.type(await screen.findByLabelText(label), "app")
  await press("Review change")
  await press("Apply")
  await screen.findByRole("dialog", { name: /^Password for app on / })
}

// Each state: the answers that differ, the caller's scope and how to reach it.
const states: [string, Record<string, StubHandler>, Scope, () => Promise<unknown>][] = [
  ["loading", { [LIST]: hang }, "admin", () => screen.findByRole("status", { name: "Loading the database instances" })],
  ["error", { [LIST]: broken }, "admin", () => screen.findByText(/Couldn't load the database instances/)],
  ["empty", { [LIST]: ok({ ...instancesDefault, instances: [], keptVolumes: [] }) }, "admin", () => screen.findByText("No database instances yet")],
  ["default", {}, "admin", () => screen.findByRole("table", { name: "Kept data volumes" })],
  ["viewer", {}, "read", () => screen.findByRole("table", { name: "Database instances" })],
  ["unhealthy", STOPPED, "operate", () => screen.findByText("Unhealthy")],
  ["worst case", { [LIST]: ok(instancesWorst) }, "admin", () => screen.findAllByText("Restarting")],
  ["sheet", {}, "admin", () => sheet()],
  ["sheet of a viewer", {}, "read", () => sheet()],
  ["sheet, worst case", { [GET]: ok(instanceDetailWorst) }, "admin", () => sheet()],
  ["sheet with marked users", { [GET]: ok(instanceDetailMarked) }, "admin", async () => {
    await sheet()
    await screen.findByText("Temporary, made by a restore")
  }],
  ["sheet loading", { [GET]: hang }, "admin", async () => {
    await press("shop-db")
    await screen.findByRole("status", { name: "Loading the databases and users" })
  }],
  ["sheet error", { [GET]: broken }, "admin", async () => {
    await press("shop-db")
    await screen.findByText(/Couldn't load the databases and users/)
  }],
  ["sheet of a stopped instance", STOPPED, "admin", async () => {
    await press("analytics")
    await screen.findByText(/^The instance is not running/)
  }],
  ["form with errors", {}, "admin", async () => {
    const user = userEvent.setup()
    await press("Add database instance")
    await user.type(await screen.findByLabelText("Name"), "Shop_DB")
    await user.type(screen.getByLabelText("Loopback port (optional)"), "15432")
    await press("Review change")
    await screen.findByText("shop-db already uses port 15432")
  }],
  ["add a database", {}, "admin", async () => {
    await sheet()
    await press("Add database")
    await screen.findByRole("dialog", { name: "Add a database to shop-db" })
  }],
  ["add a user", {}, "admin", async () => {
    await sheet()
    await press("Add user")
    await screen.findByRole("radio", { name: "Read-only" })
  }],
  ["automatic updates", {}, "admin", async () => {
    await menu("shop-db", "Automatic updates")
    await screen.findByText("An update restarts the database")
  }],
  ["automatic updates that wait", DOCKER_OFF, "admin", async () => {
    await menu("shop-db", "Automatic updates")
    await screen.findByText(WAITS)
  }],
  ["sheet, its updates wait", DOCKER_OFF, "admin", async () => {
    await sheet()
    await screen.findByText(WAITS)
  }],
  ["remove with the data", {}, "admin", async () => {
    await menu("analytics", "Remove")
    await userEvent.setup().click(await screen.findByRole("checkbox", { name: "Also delete the data volume" }))
    await screen.findByText("The databases cannot be restored")
  }],
  ["password shown once", createRoutes({ body: { value: instanceCreated } }), "admin", created],
  ["password already shown", createRoutes({ status: 404, body: { code: "change.not_found", detail: "no change c1", status: 404 } }), "admin", created],
  ["password not read", createRoutes(broken), "admin", created],
  ["superuser password", { [`${BASE}/databases.superuser.reveal/v1/reveal`]: { body: { value: superuserPassword } } }, "admin", async () => {
    await sheet()
    await press("Reveal superuser password")
    await screen.findByRole("dialog", { name: "Superuser password of shop-db" })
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
        "GET /api/v1/hosts/h1/modules/databases/availability": { body: { module: "databases", available: true, reason: null, actions: [] } },
        [LIST]: ok(instancesDefault),
        [GET]: ok(instanceDetail),
        ...routes,
      })
      const { container } = renderWithProviders(<DatabasesRoutes hostId="h1" />, { hostScope: scope })
      await reach()
      await expectNoAxeViolations(container)
      for (const dialog of document.querySelectorAll("[role=dialog]")) await expectNoAxeViolations(dialog)
    }, 20_000)

    test(`Docker missing (${theme})`, async () => {
      document.documentElement.classList.toggle("dark", theme === "dark")
      const { container } = renderWithProviders(<DockerMissing reason="Install Docker to use databases: the Docker Engine does not answer" />)
      await screen.findByRole("button", { name: "Why Docker is unavailable" })
      await expectNoAxeViolations(container)
    })
  }
})
