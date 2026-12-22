import { screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { afterEach, describe, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { destinationsDefault, plansDefault, plansRunning, plansWorst, recoveryKit, reposDefault, reposWorst, runsDefault, snapshotLs, snapshotsDefault, snapshotsRebuilt, snapshotsWorst } from "@/modules/m12-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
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

// Each state: the answers that differ, the caller's scope and how to reach it.
const STATES: [string, Record<string, StubHandler>, Scope, () => Promise<unknown>][] = [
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
    test.each(STATES)(`%s (${theme})`, async (_name, routes, scope, reach) => {
      document.documentElement.classList.toggle("dark", theme === "dark")
      stubFetch({
        [read("repo.list")]: ok({ repos: reposDefault }),
        [read("plan.list")]: ok({ plans: plansDefault }),
        [read("run.list")]: ok({ runs: runsDefault.filter((r) => r.plan === "databases"), cursor: "", module: "on", plans: [] }),
        [read("snapshot.list")]: ok({ snapshots: snapshotsDefault }),
        [read("snapshot.ls")]: ok(snapshotLs),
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
