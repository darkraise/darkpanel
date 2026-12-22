import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { afterEach, describe, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { destinationsDefault, instancesDefault, plansDefault, plansRunning, plansWorst, recoveryKit, recoveryKitUnchanged, reposDefault, reposWorst, runsDefault, scheduleNext, snapshotLs, snapshotsDefault, snapshotsRebuilt, snapshotsWorst } from "@/modules/m12-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { makeChange, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import BackupsRoutes from "./routes"

const BASE = "POST /api/v1/hosts/h1/actions"
const THEMES = ["light", "dark"] as const
const ok = (output: unknown): StubResponse => ({ body: { output } })
const hang: StubHandler = () => new Promise(() => {})
const broken: StubHandler = { status: 500, body: { code: "internal", detail: "boom", status: 500 } }
const read = (name: string) => `${BASE}/backups.${name}/v1/read`

async function menu(of: string, item: string) {
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: `Actions for ${of}` }))
  await user.click(screen.getByRole("menuitem", { name: item }))
}

const NO_REPOSITORY = { [read("repo.list")]: ok({ repos: [] }) }

// setUpRoutes answers one setup of a repository after another; codes are the
// errors their host steps fail with, none for one that completes.
function setUpRoutes(...codes: (string | undefined)[]): Record<string, StubHandler> {
  let applied = 0
  const routes: Record<string, StubHandler> = {
    ...NO_REPOSITORY,
    "POST /api/v1/actions/backups.repo.init/v1/plan": { body: makePlan("backups.repo.init") },
  }
  const changes = codes.map((code, i) => {
    const id = `c${i + 1}`
    const error = { code: "core.child_failed", message: "refused" }
    const change = makeChange("backups.repo.init", null, { id, class: "composite", ...(code !== undefined && { state: "failed", error }) })
    routes[`GET /api/v1/changes/${id}`] = { body: change }
    routes[`GET /api/v1/changes/${id}/steps`] = { body: { steps: [{ id: "attach", ordinal: 2, host: "h1", action: "backups.repo.attach/v1", state: "applying", attempt: 1, childChangeId: `${id}-child`, earlierChildChangeIds: null, childDeadline: null, error: code === undefined ? null : error }] } }
    routes[`GET /api/v1/changes/${id}-child`] = { body: makeChange("backups.repo.attach", null, { id: `${id}-child`, state: "failed", error: { code: code ?? "", message: "refused" } }) }
    return change
  })
  routes["POST /api/v1/actions/backups.repo.init/v1/apply"] = () => ({ body: changes[applied++] })
  return routes
}

async function press(name: string) {
  const button = await screen.findByRole("button", { name })
  await waitFor(() => {
    if (button.hasAttribute("disabled")) throw new Error(`${name} is disabled`)
  })
  await userEvent.setup().click(button)
}

async function setUp() {
  for (const name of ["Set up a repository", "Review change", "Apply"]) await press(name)
}

// Each state: the answers that differ, the caller's scope and how to reach it.
const states = (): [string, Record<string, StubHandler>, Scope, () => Promise<unknown>][] => [
  ["loading", { [read("repo.list")]: hang }, "admin", () => screen.findByRole("status", { name: "Loading the repositories" })],
  ["tables loading", { [read("plan.list")]: hang, [read("snapshot.list")]: hang }, "admin", () => screen.findByRole("status", { name: "Loading the snapshots" })],
  ["error", { [read("repo.list")]: broken }, "admin", () => screen.findByText(/Couldn't load the repositories/)],
  ["table errors", { [read("plan.list")]: broken, [read("snapshot.list")]: broken }, "admin", () => screen.findByText(/Couldn't load the snapshots/)],
  ["no repository", { [read("repo.list")]: ok({ repos: [] }) }, "admin", () => screen.findByText("No repository on this host")],
  ["no plans", { [read("plan.list")]: ok({ plans: [] }), [read("snapshot.list")]: ok({ snapshots: [] }) }, "admin", () => screen.findByText("No backup plans yet")],
  ["default", {}, "admin", () => screen.findByRole("table", { name: "Snapshots" })],
  ["viewer", {}, "read", () => screen.findByRole("table", { name: "Snapshots" })],
  ["running", { [read("plan.list")]: ok({ plans: plansRunning }) }, "operate", () => screen.findByText("Running")],
  ["unconfirmed", { [read("snapshot.list")]: ok({ snapshots: snapshotsRebuilt }) }, "admin", () => screen.findAllByText("Not confirmed complete")],
  [
    "worst case",
    { [read("repo.list")]: ok({ repos: reposWorst }), [read("plan.list")]: ok({ plans: plansWorst.slice(0, 20) }), [read("snapshot.list")]: ok({ snapshots: snapshotsWorst.slice(0, 20), cursor: "p2" }) },
    "admin",
    () => screen.findByRole("button", { name: "Show more" }),
  ],
  [
    "failed run",
    {},
    "admin",
    async () => {
      await userEvent.setup().click(await screen.findByRole("button", { name: "View runs of databases" }))
      await screen.findByText("The run failed: backups.no_space")
    },
  ],
  [
    "run now dialog",
    {},
    "admin",
    async () => {
      await userEvent.setup().click(await screen.findByRole("button", { name: "Run now: nightly-files" }))
      await screen.findByRole("button", { name: "Apply" })
    },
  ],
  [
    "recovery kit",
    {},
    "admin",
    async () => {
      await menu("Offsite S3", "Reveal recovery kit")
      await screen.findByRole("dialog", { name: /^Recovery kit of/ })
    },
  ],
  [
    "repository setup",
    NO_REPOSITORY,
    "admin",
    async () => {
      await press("Set up a repository")
      await screen.findByRole("combobox", { name: "Destination" })
    },
  ],
  [
    "repository exists",
    setUpRoutes("backups.repo_exists"),
    "admin",
    async () => {
      await setUp()
      await screen.findByText("A repository already exists there")
    },
  ],
  [
    "repository password",
    setUpRoutes("backups.repo_exists", "backups.wrong_password"),
    "admin",
    async () => {
      await setUp()
      await press("Use the existing repository")
      await press("Apply")
      await screen.findByLabelText("Repository password")
      await press("Use the existing repository")
      await screen.findByText("Paste the password from the recovery kit")
    },
  ],
  [
    "kit without its password",
    { ...setUpRoutes(undefined), "POST /api/v1/changes/c1/output": { body: { value: recoveryKitUnchanged } } },
    "admin",
    async () => {
      await setUp()
      await screen.findByText("The password is unchanged; Reveal shows it (step-up).")
    },
  ],
  [
    "kit already taken",
    { ...setUpRoutes(undefined), "POST /api/v1/changes/c1/output": { status: 404, body: { code: "change.not_found", detail: "no change c1", status: 404 } } },
    "admin",
    async () => {
      await setUp()
      await screen.findByText("This kit was already shown. Reveal shows it again.")
    },
  ],
  [
    "plan form",
    {},
    "admin",
    async () => {
      await menu("nightly-files", "Edit")
      await userEvent.setup().click(await screen.findByRole("switch", { name: "Stop containers while read shop_uploads" }))
      await screen.findByText(/^Next runs:/)
      await screen.findByRole("checkbox", { name: "shop-db, every database" })
    },
  ],
  [
    "plan form errors",
    { [read("schedule.check")]: { status: 400, body: { code: "request.invalid_input", detail: "systemd cannot read this schedule", status: 400 } }, "GET /api/v1/hosts/h1/resources/docker/volumes": broken },
    "admin",
    async () => {
      await press("Add plan")
      await screen.findByText("systemd cannot read this schedule")
      await screen.findByText(/Couldn't load the volumes/)
      await userEvent.setup().type(screen.getByLabelText("Paths"), "etc")
      await screen.findByText("Use absolute paths, one on each line")
    },
  ],
  [
    "snapshot browser",
    {},
    "read",
    async () => {
      await userEvent.setup().click(await screen.findByRole("link", { name: "Browse snapshot a81d33e0" }))
      await screen.findByRole("table", { name: "Folder entries" })
    },
  ],
]

afterEach(() => {
  document.documentElement.classList.remove("dark")
  vi.unstubAllGlobals()
})

describe("no axe violations in any state", () => {
  for (const theme of THEMES) {
    test.each(states())(`%s (${theme})`, async (_name, routes, scope, reach) => {
      document.documentElement.classList.toggle("dark", theme === "dark")
      stubFetch({
        [read("repo.list")]: ok({ repos: reposDefault }),
        [read("plan.list")]: ok({ plans: plansDefault }),
        [read("run.list")]: ok({ runs: runsDefault.filter((r) => r.plan === "databases"), cursor: "", module: "on", plans: [] }),
        [read("snapshot.list")]: ok({ snapshots: snapshotsDefault }),
        [read("snapshot.ls")]: ok(snapshotLs),
        [read("schedule.check")]: ok(scheduleNext),
        "GET /api/v1/hosts/h1/resources/docker/volumes": { body: { volumes: [{ name: "shop_uploads", containers: ["shop-web-1", "shop-worker-1"] }] } },
        [`${BASE}/databases.instance.list/v1/read`]: ok(instancesDefault),
        "POST /api/v1/actions/backups.destination.list/v1/read": ok({ destinations: destinationsDefault }),
        "POST /api/v1/actions/backups.destination.names/v1/read": ok({ destinations: destinationsDefault.map(({ id, name, kind, credentialsVersion }) => ({ id, name, kind, credentialsVersion })) }),
        [`${BASE}/backups.repo.reveal/v1/reveal`]: { body: { value: recoveryKit } },
        [`${BASE}/backups.plan.run/v1/plan`]: { body: makePlan("backups.plan.run", { hostId: "h1" }) },
        "GET /api/v1/hosts/h1/modules/backups/availability": { body: { module: "backups", available: true, reason: null, actions: [] } },
        ...routes,
      })
      const { container } = renderWithProviders(
        <Routes>
          <Route path="/hosts/:hostId/backups/*" element={<BackupsRoutes hostId="h1" />} />
        </Routes>,
        { path: "/hosts/h1/backups", hostScope: scope },
      )
      await reach()
      await expectNoAxeViolations(container)
      for (const dialog of document.querySelectorAll("[role=dialog]")) await expectNoAxeViolations(dialog)
    }, 20_000)
  }
})
