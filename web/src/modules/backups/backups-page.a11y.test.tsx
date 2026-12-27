import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { afterEach, describe, test, vi } from "vitest"
import type { Change, Scope } from "@/api/types"
import { destinationsDefault, destinationsRestored, instancesDefault, locationRefusal, plansDefault, plansRunning, plansWorst, recoveryKit, recoveryKitUnchanged, reposDefault, reposWorst, restoreCopyResult, restoreEmptyViewsResult, restoreFailures, restoreNoSpace, restorePlans, restoreRefusals, restoresWorst, runsDefault, scheduleNext, snapshotLs, snapshotsDefault, snapshotsIncomplete, snapshotsRebuilt, snapshotsRefused, snapshotsShared, snapshotsWorst } from "@/modules/m12-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { makeChange, makeHost, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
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

// RESTORED is web-1 on a controller that knows its repository only from it.
const RESTORED: Record<string, StubHandler> = {
  "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost()] }),
  "POST /api/v1/actions/backups.destination.list/v1/read": ok({ destinations: destinationsRestored.map((d) => ({ ...d, elsewhere: ["web-1"] })) }),
}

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

async function press(name: string | RegExp) {
  const button = await screen.findByRole("button", { name })
  await waitFor(() => {
    if (button.hasAttribute("disabled")) throw new Error(`${String(name)} is disabled`)
  })
  await userEvent.setup().click(button)
}

async function setUp() {
  for (const name of ["Set up a repository", "Review change", "Apply"]) await press(name)
}

async function runs() {
  await userEvent.setup().click(await screen.findByRole("button", { name: "View runs of databases" }))
}

async function browse() {
  await userEvent.setup().click(await screen.findByRole("link", { name: "Browse snapshot a81d33e0" }))
}

async function restore(id: string, mode?: string) {
  await press(`Restore snapshot ${id}`)
  await screen.findByRole("dialog", { name: "Restore a snapshot" })
  if (mode !== undefined) await userEvent.setup().click(screen.getByRole("radio", { name: mode }))
}

// restoreRoutes answers a restore of a copy whose change reads as over.
function restoreRoutes(over: Partial<Change>): Record<string, StubHandler> {
  const change = makeChange("backups.restore.copy", null, { hostId: "h1", ...over })
  return {
    [`${BASE}/backups.restore.copy/v1/plan`]: { body: makePlan("backups.restore.copy", { hostId: "h1" }) },
    [`${BASE}/backups.restore.copy/v1/apply`]: { status: 202, body: { ...change, state: "applying", output: null } },
    "GET /api/v1/changes/c1": { body: change },
  }
}

async function restored(title: string) {
  await restore("a81d33e0")
  await press("Review change")
  await press(/^(Apply|Restore|Delete)$/)
  await screen.findByRole("dialog", { name: title })
}

const INPLACE = `${BASE}/backups.restore.inplace/v1`

// databaseRoutes answers a restore of a database in place whose change reads as
// over.
function databaseRoutes(over: Partial<Change>): Record<string, StubHandler> {
  const change = makeChange("backups.restore.inplace", null, { hostId: "h1", ...over })
  return {
    [`${INPLACE}/plan`]: { body: makePlan("backups.restore.inplace", { hostId: "h1", diff: restorePlans.worst }) },
    [`${INPLACE}/apply`]: { status: 202, body: { ...change, state: "applying", output: null } },
    "GET /api/v1/changes/c1": { body: change },
  }
}

async function databaseRestored(title: string) {
  await restore("4f9c2a1b", "Restore in place")
  await press("Review change")
  await press(/^(Apply|Restore|Delete)$/)
  await screen.findByRole("dialog", { name: title })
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
  ["shared repository", { [read("snapshot.list")]: ok({ snapshots: snapshotsShared }) }, "admin", () => screen.findByText("Other host")],
  ["incomplete", { [read("snapshot.list")]: ok({ snapshots: snapshotsIncomplete }) }, "admin", () => screen.findAllByText("Incomplete")],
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
      await runs()
      await screen.findByText("The run failed: backups.no_space")
    },
  ],
  ["runs loading", { [read("run.list")]: hang }, "admin", async () => {
    await runs()
    await screen.findByRole("status", { name: "Loading the runs" })
  }],
  ["runs error", { [read("run.list")]: broken }, "admin", async () => {
    await runs()
    await screen.findByText(/Couldn't load the runs/)
  }],
  ["no runs", { [read("run.list")]: ok({ runs: [], cursor: "", module: "on", plans: [] }) }, "admin", async () => {
    await runs()
    await screen.findByText("No runs yet.")
  }],
  [
    "run now dialog",
    {},
    "admin",
    async () => {
      await userEvent.setup().click(await screen.findByRole("button", { name: "Run now: nightly-files" }))
      await screen.findByRole("button", { name: /^(Apply|Restore|Delete)$/ })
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
  ["restored copies", { [read("restore.list")]: ok({ restores: restoresWorst }) }, "admin", () => screen.findByRole("table", { name: "Restored copies" })],
  ["restored copies error", { [read("restore.list")]: broken }, "admin", () => screen.findByText(/Couldn't load the restored copies/)],
  ["restore a copy", {}, "admin", () => restore("a81d33e0")],
  ["restore in place", {}, "admin", () => restore("a81d33e0", "Restore in place")],
  ["restore a database in place", {}, "admin", () => restore("4f9c2a1b", "Restore in place")],
  [
    "restore an incomplete volume",
    { [read("snapshot.list")]: ok({ snapshots: snapshotsIncomplete }) },
    "admin",
    async () => {
      await restore("c02e9f17", "Restore in place")
      await screen.findByText("Incomplete snapshot")
    },
  ],
  [
    "restore an unconfirmed database",
    { [read("snapshot.list")]: ok({ snapshots: snapshotsRebuilt }) },
    "admin",
    async () => {
      await restore("4f9c2a1b", "Restore into a new database")
      await press("Review change")
      await screen.findByText("Enter a name")
    },
  ],
  [
    "restore refused for superuser rights",
    { [`${INPLACE}/plan`]: { status: restoreRefusals.superuserWorst.status, body: restoreRefusals.superuserWorst } },
    "admin",
    async () => {
      await restore("4f9c2a1b", "Restore in place")
      await press("Review change")
      await userEvent.setup().click(await screen.findByRole("checkbox", { name: "Restore with superuser rights" }))
      await screen.findByRole("region", { name: "Objects that need superuser rights" })
    },
  ],
  [
    "restore after one that needed superuser rights",
    { [read("snapshot.list")]: ok({ snapshots: snapshotsRefused }) },
    "admin",
    async () => {
      await restore("4f9c2a1b", "Restore in place")
      await screen.findByText("The last restore needed superuser rights")
    },
  ],
  [
    "restore while its plan is made",
    { [`${INPLACE}/plan`]: hang },
    "admin",
    async () => {
      await restore("4f9c2a1b", "Restore in place")
      await press("Review change")
      await screen.findByText("Reading the snapshot. This can take a minute or two.", {}, { timeout: 8000 })
    },
  ],
  [
    "restore review of a database",
    databaseRoutes({}),
    "admin",
    async () => {
      await restore("4f9c2a1b", "Restore in place")
      await press("Review change")
      await screen.findByText(/^users app, tenant_00/)
    },
  ],
  ["restore that needed superuser rights", databaseRoutes({ state: "failed", error: restoreFailures.superuser }), "admin", async () => {
    await databaseRestored("Restore a snapshot")
    await screen.findByText("This dump needs superuser rights")
  }],
  ["restore finished with empty views", databaseRoutes({ output: restoreEmptyViewsResult }), "admin", async () => {
    await databaseRestored("Restored in place")
    await screen.findByText(/^These materialized views are empty/)
  }],
  ["restore running", restoreRoutes({ state: "applying" }), "admin", () => restored("Restoring a copy")],
  ["restore finished", restoreRoutes({ output: restoreCopyResult }), "admin", () => restored("Restored a copy")],
  ["restore without room", restoreRoutes({ state: "failed", error: { code: restoreNoSpace.code, message: restoreNoSpace.detail } }), "admin", async () => {
    await restored("Restore a snapshot")
    await screen.findByText("Not enough space")
  }],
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
      await press(/^(Apply|Restore|Delete)$/)
      await screen.findByLabelText("Repository password")
      await press("Use the existing repository")
      await screen.findByText("Paste the password from the recovery kit")
    },
  ],
  ["repository to set up again", RESTORED, "admin", () => screen.findByRole("button", { name: "Set up again: Offsite S3" })],
  [
    "repository set up again without a password",
    RESTORED,
    "admin",
    async () => {
      await press("Set up again: Offsite S3")
      await press("Set up again")
      await screen.findByText("Paste the password from the recovery kit")
    },
  ],
  [
    "repository set up again at a refused location",
    {
      ...RESTORED,
      "POST /api/v1/actions/backups.repo.adopt/v1/plan": {
        status: 422,
        body: { type: "about:blank", title: "Invalid input", status: 422, code: "request.invalid_input", detail: "the repository input is invalid", errors: [{ path: "/location", message: locationRefusal }] },
      },
    },
    "admin",
    async () => {
      await press("Set up again: Offsite S3")
      await userEvent.setup().type(await screen.findByLabelText("Repository password"), "pasted")
      await press("Set up again")
      await screen.findByText(locationRefusal)
    },
  ],
  [
    "repository under another name",
    { ...RESTORED, [read("repo.list")]: ok({ repos: [{ ...reposDefault[0], location: `${destinationsDefault[0]!.location}/old-name` }] }) },
    "admin",
    () => screen.findByText("Under another name"),
  ],
  [
    "forget without a held password",
    { ...RESTORED, [read("plan.list")]: ok({ plans: [] }), [`${BASE}/backups.repo.forget/v1/plan`]: { body: makePlan("backups.repo.forget", { hostId: "h1", confirmation: "web-1" }) } },
    "admin",
    async () => {
      await screen.findByText("Password not held by Darkpanel")
      await menu("Offsite S3", "Forget")
      await screen.findByText(/^Save the recovery kit first/)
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
      await userEvent.setup().click(await screen.findByRole("switch", { name: "Stop containers while reading shop_uploads" }))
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
      await browse()
      await screen.findByRole("table", { name: "Folder entries" })
    },
  ],
  ["snapshot browser loading", { [read("snapshot.ls")]: hang }, "admin", async () => {
    await browse()
    await screen.findByRole("status", { name: "Loading the folder" })
  }],
  ["snapshot browser error", { [read("snapshot.ls")]: broken }, "admin", async () => {
    await browse()
    await screen.findByText(/Couldn't load the folder/)
  }],
  ["empty folder", { [read("snapshot.ls")]: ok({ path: "/", entries: [] }) }, "admin", async () => {
    await browse()
    await screen.findByText("This folder is empty.")
  }],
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
        [read("restore.list")]: ok({ restores: [] }),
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
