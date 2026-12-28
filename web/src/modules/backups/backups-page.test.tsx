import { act, cleanup, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { Link, Route, Routes, useParams } from "react-router"
import { afterEach, describe, expect, test, vi } from "vitest"
import type { Scope, Session } from "@/api/types"
import { StepUpProvider } from "@/components/step-up-dialog"
import { destinationsDefault, destinationsRestored, plansDefault, plansRunning, plansWorst, recoveryKit, reposDefault, reposWorst, restoresDefault, runsDefault, snapshotsDefault, snapshotsIncomplete, snapshotsRebuilt, snapshotsShared, snapshotsWorst } from "@/modules/m12-fixtures"
import { adminSession, makeChange, makeHost, makePlan, memberSession, renderWithProviders, stubFetch, type FetchCall, type StubHandler, type StubResponse } from "@/test/utils"
import { BackupsPage } from "./backups-page"
import { kitText } from "./kit"
import BackupsRoutes from "./routes"

const BASE = "POST /api/v1/hosts/h1/actions"
const PLANS = `${BASE}/backups.plan.list/v1/read`
const REPOS = `${BASE}/backups.repo.list/v1/read`
const RUNS = `${BASE}/backups.run.list/v1/read`
const SNAPSHOTS = `${BASE}/backups.snapshot.list/v1/read`
const RESTORES = `${BASE}/backups.restore.list/v1/read`
const NAMES = "POST /api/v1/actions/backups.destination.names/v1/read"
const DESTINATIONS = "POST /api/v1/actions/backups.destination.list/v1/read"
const HOSTS = "POST /api/v1/actions/core.host.list/v1/read"
const REVEAL = `${BASE}/backups.repo.reveal/v1/reveal`
const ok = (output: unknown): StubResponse => ({ body: { output } })
const problem = (status: number, code: string, detail: string): StubResponse => ({ status, body: { type: "about:blank", title: detail, status, detail, code } })

function render(scope: Scope = "admin", routes: Record<string, StubHandler> = {}, session: Session = adminSession) {
  const calls = stubFetch({
    [REPOS]: ok({ repos: reposDefault }),
    [PLANS]: ok({ plans: plansDefault }),
    [RUNS]: ok({ runs: runsDefault, cursor: "", module: "on", plans: [] }),
    [SNAPSHOTS]: ok({ snapshots: snapshotsDefault }),
    [RESTORES]: ok({ restores: [] }),
    [NAMES]: ok({ destinations: destinationsDefault.map(({ id, name, kind, credentialsVersion }) => ({ id, name, kind, credentialsVersion })) }),
    [DESTINATIONS]: ok({ destinations: destinationsDefault }),
    "GET /api/v1/hosts/h1/modules/backups/availability": { body: { module: "backups", available: true, reason: null, actions: [] } },
    ...routes,
  })
  const { client } = renderWithProviders(
    <StepUpProvider>
      <BackupsPage hostId="h1" />
      <Toaster />
    </StepUpProvider>,
    { hostScope: scope, session },
  )
  return Object.assign(calls, { client })
}

const reads = (calls: FetchCall[], name: string) => calls.filter((c) => c.path.includes(`/${name}/`))
const plansTable = () => screen.findByRole("table", { name: "Backup plans" })
const row = async (slug: string) => within(await plansTable()).getByText(slug).closest("tr")!

afterEach(() => {
  toast.dismiss()
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe("repositories", () => {
  test("an admin sees the location, figures and credentials that are out of date", async () => {
    render("admin", { [REPOS]: ok({ repos: [{ ...reposDefault[0], credentialsVersion: 1 }] }) })
    expect(await screen.findByText("Offsite S3 (S3)")).toBeTruthy()
    expect(screen.getByText(reposDefault[0]!.location!)).toBeTruthy()
    expect(screen.getByText("17.4 GiB")).toBeTruthy()
    expect(screen.getByText("142")).toBeTruthy()
    expect(await screen.findByText("Credentials out of date")).toBeTruthy()
  })

  test("credentials of the destination's version carry no label", async () => {
    const calls = render()
    await screen.findByText("Offsite S3 (S3)")
    await waitFor(() => expect(reads(calls, "backups.destination.names")).toHaveLength(1))
    expect(screen.queryByText("Credentials out of date")).toBeNull()
  })

  test("a size that was never read and a check that never ran say so", async () => {
    render("admin", { [REPOS]: ok({ repos: [{ ...reposDefault[0], size: 0, lastCheck: null }] }) })
    expect(await screen.findByText("Not measured yet")).toBeTruthy()
    expect(screen.getByText("Never")).toBeTruthy()
  })

  test("the place of a repository names the port of its SFTP server", async () => {
    const sftp = destinationsDefault.find((d) => d.sftp != null)!
    const at = { ...sftp, sftp: { ...sftp.sftp!, port: 2222 } }
    render("admin", { [DESTINATIONS]: ok({ destinations: [at] }), [REPOS]: ok({ repos: [{ ...reposDefault[0], destination: at.id, location: `${at.location}/web-1` }] }) })
    expect(await screen.findByText(`${at.location}/web-1 (port 2222)`)).toBeTruthy()
  })

  test("no repository shows the empty state and reads no snapshots", async () => {
    const calls = render("admin", { [REPOS]: ok({ repos: [] }), [PLANS]: ok({ plans: [] }) })
    expect(await screen.findByText("No repository on this host")).toBeTruthy()
    expect(screen.queryByText("Snapshots")).toBeNull()
    expect(reads(calls, "backups.snapshot.list")).toHaveLength(0)
  })

  test("Reveal asks for a code, shows the kit and forgets it on Done", async () => {
    let elevated = false
    render("admin", {
      [REVEAL]: () => (elevated ? { body: { value: recoveryKit } } : problem(403, "auth.step_up_required", "enter an authenticator code to continue")),
      "POST /api/v1/auth/step-up": () => {
        elevated = true
        return { status: 204 }
      },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Actions for Offsite S3" }))
    await user.click(screen.getByRole("menuitem", { name: "Reveal recovery kit" }))
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await user.click(screen.getByRole("button", { name: "Verify" }))
    const dialog = await screen.findByRole("dialog", { name: /^Recovery kit of/ })
    expect((within(dialog).getByLabelText("Password") as HTMLInputElement).value).toBe(recoveryKit.password)
    expect(within(dialog).getByText("Store this outside Darkpanel; without it the backups cannot be read.")).toBeTruthy()
    await user.click(within(dialog).getByRole("button", { name: "Done" }))
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(document.body.innerHTML).not.toContain(recoveryKit.password)
  })

  test("a kit that only its host vouches for says so", async () => {
    const caution = "Only the host vouches for this kit: the controller does not have the destination."
    render("admin", { [REVEAL]: { body: { value: { ...recoveryKit, caution } } } })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Actions for Offsite S3" }))
    await user.click(screen.getByRole("menuitem", { name: "Reveal recovery kit" }))
    const dialog = await screen.findByRole("dialog", { name: /^Recovery kit of/ })
    expect(within(dialog).getByRole("alert").textContent).toBe(caution)
    expect(kitText("web-1", { ...recoveryKit, caution }).split("\n").slice(1, 4)).toEqual(["Store this outside Darkpanel; without it the backups cannot be read.", caution, ""])
  })

  test("a cancelled code shows no error, a refused reveal its reason", async () => {
    let answer = problem(403, "auth.step_up_required", "enter an authenticator code to continue")
    render("admin", { [REVEAL]: () => answer })
    const user = userEvent.setup()
    const reveal = async () => {
      await user.click(await screen.findByRole("button", { name: "Actions for Offsite S3" }))
      await user.click(screen.getByRole("menuitem", { name: "Reveal recovery kit" }))
    }
    await reveal()
    await user.click(await screen.findByRole("button", { name: "Cancel" }))
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(screen.queryByRole("alert")).toBeNull()
    answer = problem(503, "unavailable", "the host did not answer in time")
    await reveal()
    expect(await screen.findByText("Couldn't reveal the recovery kit: the host did not answer in time")).toBeTruthy()
  })

  test("Forget names the plans in use, and without one plans the forget", async () => {
    const plans: unknown[] = []
    const forget: StubHandler = (c) => {
      plans.push(c.body)
      return { body: makePlan("backups.repo.forget", { hostId: "h1", confirmation: "web-1" }) }
    }
    render("admin", { [REPOS]: ok({ repos: [reposDefault[0], { ...reposDefault[0], destination: "dst-03", destinationName: "Storage box", kind: "sftp" }] }), [`${BASE}/backups.repo.forget/v1/plan`]: forget })
    await plansTable()
    const user = userEvent.setup()
    await user.click(screen.getByRole("button", { name: "Actions for Offsite S3" }))
    const used = screen.getByRole("menuitem", { name: /Forget/ })
    expect(used.textContent).toContain("Used by 3 plans")
    expect(used.getAttribute("aria-disabled") ?? used.getAttribute("data-disabled")).not.toBeNull()
    await user.keyboard("{Escape}")
    await user.click(screen.getByRole("button", { name: "Actions for Storage box" }))
    await user.click(screen.getByRole("menuitem", { name: "Forget" }))
    expect(await screen.findByLabelText("Type web-1 to confirm")).toBeTruthy()
    expect(screen.getByText("Darkpanel forgets the repository on this host. Its data at the destination stays.")).toBeTruthy()
    expect(plans).toEqual([{ input: { destination: "dst-03" } }])
  })
})

describe("a repository the controller knows only from the host", () => {
  const routes = (over: object = {}): Record<string, StubHandler> => ({
    [HOSTS]: ok({ hosts: [makeHost()] }),
    [DESTINATIONS]: ok({ destinations: [{ ...destinationsRestored[0], ...over }] }),
    [REPOS]: ok({ repos: [{ ...reposDefault[0], credentialsVersion: 1 }] }),
    [PLANS]: ok({ plans: [] }),
    [`${BASE}/backups.repo.forget/v1/plan`]: { body: makePlan("backups.repo.forget", { hostId: "h1", confirmation: "web-1" }) },
  })
  async function forget() {
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Actions for Offsite S3" }))
    await user.click(screen.getByRole("menuitem", { name: "Forget" }))
    await screen.findByLabelText("Type web-1 to confirm")
  }

  test("says that it is sent no new credentials, not that they are out of date", async () => {
    render("admin", routes())
    expect(await screen.findByText("No new credentials")).toBeTruthy()
    expect(screen.getByRole("button", { name: "Set up again: Offsite S3" }).textContent).toBe("Set up again")
    expect(screen.queryByText("Credentials out of date")).toBeNull()
  })

  test("Forget asks to save the kit first when the controller holds no password", async () => {
    render("admin", routes())
    await screen.findByText("Password not held by Darkpanel")
    await forget()
    expect(screen.getByText("Save the recovery kit first: Darkpanel does not hold the password, and forgetting deletes the host's copy. The data at the destination stays.")).toBeTruthy()
  })

  test("Forget promises no loss when the controller holds it", async () => {
    render("admin", routes({ withoutPassword: [] }))
    await screen.findByText("No new credentials")
    await forget()
    expect(screen.getByText("Darkpanel forgets the repository on this host. Its data at the destination stays.")).toBeTruthy()
  })

  test("one that lies elsewhere is shown beside the place of its destination", async () => {
    const location = "s3:https://s3.eu-central-1.amazonaws.com/acme-new/darkpanel/web-1"
    render("admin", { ...routes({ elsewhere: ["web-1"] }), [REPOS]: ok({ repos: [{ ...reposDefault[0], location }] }) })
    expect(await screen.findByText("Not where Darkpanel expects it")).toBeTruthy()
    expect(screen.getByText(location).previousElementSibling?.textContent).toBe("Location")
    expect(screen.getByText(destinationsRestored[0]!.location).previousElementSibling?.textContent).toBe("Location of the destination")
  })

  const [atS3, , atBox] = destinationsRestored
  test.each([
    ["once it is sent no credentials", atS3!, `${atS3!.location}/old-name`, ["web-1"], "The host has it under another name than an admin set it up. If that is right, set it up again with the location from the recovery kit."],
    [
      "while its setup stands, also after the destination has another user",
      { ...atBox!, id: atS3!.id },
      "sftp:before@u12345.your-storagebox.de:/backups/old-name",
      [],
      "The host has it under another name than an admin set it up. If that is right, withhold the credentials from the host at the destination, then set it up again with the location from the recovery kit.",
    ],
  ])("one under another name at the destination says what to do: %s", async (_when, destination, location, credentialsWithheld, tip) => {
    render("admin", {
      ...routes(),
      [DESTINATIONS]: ok({ destinations: [{ ...destination, elsewhere: ["web-1"], credentialsWithheld, withoutPassword: [] }] }),
      [REPOS]: ok({ repos: [{ ...reposDefault[0], location }] }),
    })
    expect(await screen.findByText("Under another name")).toBeTruthy()
    expect(screen.queryByText("Not where Darkpanel expects it")).toBeNull()
    expect(screen.queryByText("Location of the destination")).toBeNull()
    await userEvent.setup().click(screen.getByRole("button", { name: "About: Under another name" }))
    expect((await screen.findAllByText(tip)).length).toBeGreaterThan(0)
  })

  test("an admin of this host only is not offered what a fleet admin has to do", async () => {
    const calls = render("admin", routes(), memberSession())
    expect(await screen.findByText("Credentials out of date")).toBeTruthy()
    expect(screen.queryByRole("button", { name: /^Set up again/ })).toBeNull()
    expect(reads(calls, "backups.destination.list")).toHaveLength(0)
  })
})

// HostSwitch gives the mounted routes another host.
function HostSwitch() {
  const { hostId = "" } = useParams()
  return (
    <>
      <Link to="/hosts/h2/backups">Go to h2</Link>
      <BackupsRoutes hostId={hostId} />
    </>
  )
}

describe("switching to another host", () => {
  function renderHosts(routes: Record<string, StubHandler>) {
    const both: Record<string, StubHandler> = {}
    for (const h of ["h1", "h2"]) {
      const on = (route: string) => route.replace("/hosts/h1/", `/hosts/${h}/`)
      both[on(REPOS)] = ok({ repos: reposDefault })
      both[on(PLANS)] = ok({ plans: plansDefault })
      both[on(SNAPSHOTS)] = ok({ snapshots: snapshotsDefault })
      both[on("GET /api/v1/hosts/h1/modules/backups/availability")] = { body: { module: "backups", available: true, reason: null, actions: [] } }
    }
    const calls = stubFetch({ ...both, ...routes })
    renderWithProviders(
      <Routes>
        <Route path="/hosts/:hostId/backups/*" element={<HostSwitch />} />
      </Routes>,
      { path: "/hosts/h1/backups" },
    )
    return calls
  }

  test("a kit still being revealed for the first host never shows on the second", async () => {
    let answer: (r: StubResponse) => void = () => {}
    const calls = renderHosts({ [REVEAL]: () => new Promise((resolve) => (answer = resolve)) })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Actions for Offsite S3" }))
    await user.click(screen.getByRole("menuitem", { name: "Reveal recovery kit" }))
    await waitFor(() => expect(reads(calls, "backups.repo.reveal")).toHaveLength(1))
    await user.click(screen.getByRole("link", { name: "Go to h2" }))
    await waitFor(() => expect(calls.some((c) => c.path.includes("/hosts/h2/actions/backups.repo.list/"))).toBe(true))
    answer({ body: { value: recoveryKit } })
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(screen.queryByRole("dialog")).toBeNull()
    expect(document.body.innerHTML).not.toContain(recoveryKit.password)
  })

  test("a change asked for on the first host is not planned on the second", async () => {
    const planned: string[] = []
    const plan: StubHandler = (c) => {
      planned.push(c.path)
      return { body: makePlan("backups.plan.run", { hostId: "h1" }) }
    }
    renderHosts({ [`${BASE}/backups.plan.run/v1/plan`]: plan, "POST /api/v1/hosts/h2/actions/backups.plan.run/v1/plan": plan })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Run now: nightly-files" }))
    await screen.findByRole("button", { name: "Apply" })
    // The browser's Back reaches another host while the dialog is open.
    screen.getByText("Go to h2").click()
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    await plansTable()
    expect(planned).toEqual(["/api/v1/hosts/h1/actions/backups.plan.run/v1/plan"])
  })
})

describe("plans", () => {
  test("a plan shows its sources, schedule, next run and last run in words", async () => {
    render("admin", { [PLANS]: ok({ plans: [plansDefault[0], { ...plansDefault[1], enabled: false, nextRun: "", lastRunState: "", lastRunAt: "" }] }) })
    expect(within(await row("nightly-files")).getByText("2 paths, 1 volume")).toBeTruthy()
    expect(within(await row("nightly-files")).getByText("Daily at 02:30, up to 15 minutes later")).toBeTruthy()
    expect(within(await row("nightly-files")).getByText("Succeeded")).toBeTruthy()
    expect(within(await row("databases")).getByText("2 database instances")).toBeTruthy()
    expect(within(await row("databases")).getByText("Disabled")).toBeTruthy()
    expect(within(await row("databases")).getByText("Not run yet")).toBeTruthy()
  })

  test("no plans still lists the snapshots of the repository", async () => {
    render("admin", { [PLANS]: ok({ plans: [] }) })
    expect(await screen.findByText("No backup plans yet")).toBeTruthy()
    expect(await screen.findByRole("table", { name: "Snapshots" })).toBeTruthy()
  })

  test("Run now gives the toast Started, then the row reads Running and ends with its state", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let plans = plansDefault
    const planned: unknown[] = []
    const calls = render("operate", {
      [PLANS]: () => ok({ plans }),
      [`${BASE}/backups.plan.run/v1/plan`]: (c) => {
        planned.push(c.body)
        return { body: makePlan("backups.plan.run", { hostId: "h1" }) }
      },
      [`${BASE}/backups.plan.run/v1/apply`]: () => {
        plans = plansRunning
        return { body: makeChange("backups.plan.run", { slug: "nightly-files" }, { class: "compensable" }) }
      },
    })
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    await user.click(await screen.findByRole("button", { name: "Run now: nightly-files" }))
    await user.click(await screen.findByRole("button", { name: "Apply" }))
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe("Started"))
    expect(planned).toEqual([{ input: { slug: "nightly-files" } }])
    await screen.findByTestId("change-done")
    await user.keyboard("{Escape}")
    expect(await within(await row("nightly-files")).findByText("Running")).toBeTruthy()
    expect(screen.getByRole("button", { name: "Run now: nightly-files" }).getAttribute("aria-disabled")).toBe("true")
    const listed = reads(calls, "backups.snapshot.list").length

    plans = plansDefault.map((p, i) => (i === 0 ? { ...p, lastRunState: "partial", lastRunAt: "2026-12-12T09:40:00Z" } : p))
    await vi.advanceTimersByTimeAsync(5100)
    await waitFor(async () => expect(within(await row("nightly-files")).getByRole("status").textContent).toBe("Partial"))
    await waitFor(() => expect(reads(calls, "backups.snapshot.list").length).toBeGreaterThan(listed))
  }, 20_000)

  test("a plan that runs cannot be started again", async () => {
    const calls = render("admin", { [PLANS]: ok({ plans: plansRunning }) })
    await userEvent.setup().click(await screen.findByRole("button", { name: "Run now: nightly-files" }))
    expect(screen.queryByRole("dialog")).toBeNull()
    expect(reads(calls, "backups.plan.run")).toHaveLength(0)
  })

  test.each([
    ["Disable", "nightly-files", "backups.plan.disable"],
    ["Enable", "databases", "backups.plan.enable"],
    ["Delete", "nightly-files", "backups.plan.delete"],
  ])("%s plans its action", async (item, slug, action) => {
    const planned: unknown[] = []
    render("admin", {
      [PLANS]: ok({ plans: plansDefault.map((p) => (p.slug === "databases" ? { ...p, enabled: false } : p)) }),
      [`${BASE}/${action}/v1/plan`]: (c) => {
        planned.push(c.body)
        return { body: makePlan(action, { hostId: "h1" }) }
      },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: `Actions for ${slug}` }))
    await user.click(screen.getByRole("menuitem", { name: item }))
    await screen.findByRole("button", { name: item === "Delete" ? "Delete" : "Apply" })
    expect(planned).toEqual([{ input: { slug } }])
  })
})

describe("runs", () => {
  test("a failed run opens its error and each snapshot's outcome, and gives the focus back", async () => {
    const calls = render("read")
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "View runs of databases" }))
    const runs = await screen.findByRole("region", { name: "Runs of databases" })
    await waitFor(() => expect(document.activeElement).toBe(runs))
    expect(await within(runs).findByText("The run failed: backups.no_space")).toBeTruthy()
    expect(within(runs).getAllByText("pg_dump: could not write to output: no space left on device")).toHaveLength(1)
    expect(within(runs).getByText("Database shop-db/shop")).toBeTruthy()
    expect(within(runs).getByText("Database analytics/events")).toBeTruthy()
    expect(reads(calls, "backups.run.list")[0]?.body).toEqual({ input: { plan: "databases" } })
    await user.click(within(runs).getByRole("button", { name: "Close runs" }))
    expect(screen.queryByRole("region", { name: "Runs of databases" })).toBeNull()
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "View runs of databases" }))
  })

  test("a partial run names the source that failed; the newest of many runs come first", async () => {
    const base = runsDefault[0]!
    const runs = Array.from({ length: 25 }, (_, i) => ({ ...base, id: `R${String(i).padStart(2, "0")}`, errorCode: undefined, cause: undefined, state: "partial" as const, snapshots: [{ ...base.snapshots[1]!, source: `db/s${i}`, errorCode: "backups.busy", cause: `lock ${i}` }] }))
    render("read", { [RUNS]: ok({ runs, cursor: "", module: "on", plans: [] }) })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "View runs of databases" }))
    const list = await screen.findByRole("list", { name: "Runs of databases" })
    expect(within(list).getByText("backups.busy: lock 24")).toBeTruthy()
    expect(within(list).queryByText("backups.busy: lock 14")).toBeNull()
    await user.click(screen.getByRole("button", { name: "Show more" }))
    expect(within(list).getByText("backups.busy: lock 14")).toBeTruthy()
    expect(within(list).queryByText("backups.busy: lock 4")).toBeNull()
  })

  test("Show more gives its focus to the text beside it once all runs are shown", async () => {
    const runs = Array.from({ length: 22 }, (_, i) => ({ ...runsDefault[0]!, id: `R${i}` }))
    render("read", { [RUNS]: ok({ runs, cursor: "", module: "on", plans: [] }) })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "View runs of databases" }))
    const more = await screen.findByRole("button", { name: "Show more" })
    more.focus()
    await user.keyboard("{Enter}")
    expect([screen.getByText("Showing 20 runs").isConnected, document.activeElement === more]).toEqual([true, true])
    await user.keyboard("{Enter}")
    const all = screen.getByText("Showing all 22 runs")
    expect(more.isConnected).toBe(false)
    await waitFor(() => expect(document.activeElement).toBe(all))
  })

  test("a run whose sources are stored but whose later step failed says so", async () => {
    const base = runsDefault[0]!
    const run = { ...base, id: "R1", state: "partial" as const, errorCode: "backups.restic_failed", cause: "repository is already locked", snapshots: [{ ...base.snapshots[0]!, state: "succeeded" as const, errorCode: undefined, cause: undefined }] }
    render("read", { [RUNS]: ok({ runs: [run], cursor: "", module: "on", plans: [] }) })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "View runs of databases" }))
    expect(await screen.findByText("The sources are stored, but a later step failed: backups.restic_failed")).toBeTruthy()
    expect(screen.queryByText(/Some sources failed/)).toBeNull()
    expect(screen.getByText("repository is already locked")).toBeTruthy()
  })

  test("a run that failed before its first source shows its error alone", async () => {
    const run = { ...runsDefault[0]!, id: "R1", state: "failed" as const, errorCode: "tools.checksum_mismatch", cause: "restic does not match its pinned checksum", snapshots: [] }
    render("read", { [RUNS]: ok({ runs: [run], cursor: "", module: "on", plans: [] }) })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "View runs of databases" }))
    expect(await screen.findByText("The run failed: tools.checksum_mismatch")).toBeTruthy()
  })

  test("a plan without a run says so, and a failed read can be retried", async () => {
    let answer = problem(503, "unavailable", "the host did not answer in time")
    render("read", { [RUNS]: () => answer })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "View runs of databases" }))
    expect(await screen.findByText("Couldn't load the runs: the host did not answer in time")).toBeTruthy()
    answer = ok({ runs: [], cursor: "", module: "on", plans: [] })
    await user.click(screen.getByRole("button", { name: "Retry" }))
    expect(await screen.findByText("No runs yet.")).toBeTruthy()
  })
})

test.each([
  ["2026-12-12T03:40:00Z", "2026-12-12T03:42:00Z", /^\S+ \d+(, \d{4})?, \d\d:40 to \d\d:42$/],
  ["2026-12-10T03:40:00Z", "2026-12-12T03:42:00Z", /^\S+ \d+(, \d{4})?, \d\d:40 to \S+ \d+(, \d{4})?, \d\d:42$/],
])("a run from %s to %s names its day once when it can", async (start, end, want) => {
  render("read", { [RUNS]: ok({ runs: [{ ...runsDefault[1]!, start, end }], cursor: "", module: "on", plans: [] }) })
  await userEvent.setup().click(await screen.findByRole("button", { name: "View runs of databases" }))
  expect(await screen.findByText(want)).toBeTruthy()
})

test("the kit downloads as a text file that names what a restore needs", () => {
  expect(kitText("web-1", recoveryKit).split("\n")).toEqual([
    "Recovery kit of web-1",
    "Store this outside Darkpanel; without it the backups cannot be read.",
    "",
    `Location: ${recoveryKit.location}`,
    `Password: ${recoveryKit.password}`,
    `Restore command: ${recoveryKit.restoreCommand}`,
    `Also needed: ${recoveryKit.alsoNeeded}`,
    `restic version: ${recoveryKit.resticVersion}`,
    "",
  ])
})

describe("snapshots", () => {
  test("are narrowed to a plan or a source", async () => {
    render("read")
    const user = userEvent.setup()
    const table = await screen.findByRole("table", { name: "Snapshots" })
    const sources = () => within(screen.getByRole("table", { name: "Snapshots" })).getAllByRole("row").slice(1).map((r) => within(r).getAllByRole("cell")[3]!.textContent)
    expect(within(table).getAllByRole("row")).toHaveLength(5)
    await user.click(screen.getByRole("combobox", { name: "Show" }))
    expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual(["All snapshots", "Plan databases", "Plan nightly-files", "Database shop-db/shop", "Files /etc, /srv/www", "Files /srv/www", "Volume shop_uploads"])
    await user.click(screen.getByRole("option", { name: "Plan nightly-files" }))
    expect(sources()).toEqual(["/etc, /srv/www", "shop_uploads"])
    expect(screen.getByText("2 of the 4 snapshots")).toBeTruthy()
    await user.click(screen.getByRole("combobox", { name: "Show" }))
    await user.click(screen.getByRole("option", { name: "Database shop-db/shop" }))
    expect(sources()).toEqual(["shop-db/shop"])
  })

  test("Browse is offered for files and volumes, not for a database", async () => {
    render("read")
    const table = await screen.findByRole("table", { name: "Snapshots" })
    expect(within(table).getAllByRole("link").map((l) => l.getAttribute("href"))).toEqual([
      "/hosts/h1/backups/snapshots/dst-01/a81d33e0f2c4",
      "/hosts/h1/backups/snapshots/dst-01/c02e9f17b8a1",
      "/hosts/h1/backups/snapshots/dst-01/9e7b1c04aa3f",
    ])
    expect(within(table).getByText("Pre-restore")).toBeTruthy()
  })

  test("a dump nothing confirms says so", async () => {
    render("read", { [SNAPSHOTS]: ok({ snapshots: snapshotsRebuilt }) })
    expect(await screen.findAllByText("Not confirmed complete")).toHaveLength(2)
    expect(screen.getByText("This host has no record of these dumps, so nothing tells whether they finished.")).toBeTruthy()
  })

  test("one of another host at the repository says so", async () => {
    render("read", { [SNAPSHOTS]: ok({ snapshots: snapshotsShared }) })
    const row = (await screen.findByText("Other host")).closest("tr")!
    expect(within(row).getByRole("link").getAttribute("href")).toMatch(/e3b0c44298fc$/)
    expect(screen.getByText("Other host: another one uses this repository, or this host was enrolled anew since.")).toBeTruthy()
  })

  test("one that lacks files says so", async () => {
    render("read", { [SNAPSHOTS]: ok({ snapshots: snapshotsIncomplete }) })
    expect(await screen.findAllByText("Incomplete")).toHaveLength(2)
    expect(screen.getByText("Incomplete: restic could not read every file, or a container used the volume meanwhile.")).toBeTruthy()
  })

  test("Show more reads the next page with the cursor, and a failed page keeps the rows", async () => {
    const asked: unknown[] = []
    let fail = true
    render("read", {
      [SNAPSHOTS]: (c) => {
        const { cursor } = (c.body as { input: { cursor?: string } }).input
        asked.push(cursor)
        if (cursor === undefined) return ok({ snapshots: snapshotsWorst.slice(0, 20), cursor: "page-2" })
        return fail ? problem(503, "unavailable", "the destination did not answer") : ok({ snapshots: snapshotsWorst.slice(20, 30) })
      },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Show more" }))
    expect(await screen.findByText("Couldn't load more snapshots: the destination did not answer")).toBeTruthy()
    const table = screen.getByRole("table", { name: "Snapshots" })
    expect(within(table).getAllByRole("row")).toHaveLength(21)
    fail = false
    await user.click(screen.getByRole("button", { name: "Retry" }))
    await waitFor(() => expect(within(table).getAllByRole("row")).toHaveLength(31))
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull()
    expect(asked).toEqual([undefined, "page-2", "page-2"])
  })

  test("with two repositories the list follows the one picked", async () => {
    const asked: unknown[] = []
    render("read", {
      [REPOS]: ok({ repos: reposWorst }),
      [SNAPSHOTS]: (c) => {
        asked.push((c.body as { input: { repo: string } }).input.repo)
        return ok({ snapshots: [] })
      },
    })
    expect(await screen.findByText("No snapshots yet. The first run of a plan makes them.")).toBeTruthy()
    const user = userEvent.setup()
    await user.click(screen.getByRole("combobox", { name: "Repository" }))
    await user.click(await screen.findByRole("option", { name: /^Storage box/ }))
    await waitFor(() => expect(asked).toEqual(["dst-01", "dst-03"]))
  })

  test("with two repositories the list opens on the one that a plan uses", async () => {
    const asked: unknown[] = []
    render("read", {
      [REPOS]: ok({ repos: reposWorst }),
      [PLANS]: ok({ plans: [{ ...plansDefault[0], repo: "dst-03" }] }),
      [SNAPSHOTS]: (c) => {
        asked.push((c.body as { input: { repo: string } }).input.repo)
        return ok({ snapshots: [] })
      },
    })
    expect(await screen.findByText("No snapshots yet. The first run of a plan makes them.")).toBeTruthy()
    expect(asked).toEqual(["dst-03"])
  })
})

describe("roles and states", () => {
  test("a viewer reads everything and has no action, no location and no label of the destinations", async () => {
    const calls = render("read", { [REPOS]: ok({ repos: [{ ...reposDefault[0], location: undefined, credentialsVersion: 1 }] }) })
    await plansTable()
    await screen.findByRole("table", { name: "Snapshots" })
    expect(screen.queryByText("Location")).toBeNull()
    expect(screen.queryByText("Credentials out of date")).toBeNull()
    expect(new Set(screen.getAllByRole("button").map((b) => b.textContent))).toEqual(new Set(["View runs"]))
    expect(reads(calls, "backups.destination.names")).toHaveLength(0)
  })

  test("an operator has Run now and no menu", async () => {
    render("operate")
    await plansTable()
    await screen.findByRole("table", { name: "Snapshots" })
    expect(new Set(screen.getAllByRole("button").map((b) => b.textContent))).toEqual(new Set(["View runs", "Run now"]))
  })

  test("a fleet admin can set up a repository, also a second one while a destination is free", async () => {
    render("admin", { [REPOS]: ok({ repos: [] }) })
    expect(await screen.findByRole("button", { name: "Set up a repository" })).toBeTruthy()
    cleanup()
    render()
    expect(await screen.findByRole("button", { name: "Set up a repository" })).toBeTruthy()
    cleanup()
    render("admin", { [REPOS]: ok({ repos: reposWorst }) })
    await screen.findByText("Credentials out of date")
    expect(screen.queryByRole("button", { name: "Set up a repository" })).toBeNull()
  })

  test("an admin of this host only is sent to a fleet admin, and can add a plan", async () => {
    render("admin", { [REPOS]: ok({ repos: [] }) }, memberSession())
    expect(await screen.findByText("Ask a fleet admin to set up a repository.")).toBeTruthy()
    expect(screen.queryByRole("button", { name: "Set up a repository" })).toBeNull()
    cleanup()
    const calls = render("admin", {}, memberSession())
    await plansTable()
    await waitFor(() => expect(reads(calls, "backups.destination.names")).toHaveLength(1))
    expect(screen.getByRole("button", { name: "Add plan" })).toBeTruthy()
    expect(screen.queryByRole("button", { name: "Set up a repository" })).toBeNull()
  })

  test.each(["read", "operate"] as const)("without a repository or a plan a caller who may %s has nothing to press", async (scope) => {
    render(scope, { [REPOS]: ok({ repos: [] }) }, memberSession())
    expect(await screen.findByText("A repository holds this host's snapshots at a backup destination.")).toBeTruthy()
    expect(screen.queryAllByRole("button")).toHaveLength(0)
    cleanup()
    render(scope, { [PLANS]: ok({ plans: [] }), [SNAPSHOTS]: ok({ snapshots: [] }) }, memberSession())
    await screen.findByText("No backup plans yet")
    await screen.findByText("No snapshots yet. The first run of a plan makes them.")
    expect(screen.queryAllByRole("button")).toHaveLength(0)
  })

  test.each([
    ["the repositories", REPOS, "Couldn't load the repositories: the host did not answer in time"],
    ["the plans", PLANS, "Couldn't load the backup plans: the host did not answer in time"],
    ["the snapshots", SNAPSHOTS, "Couldn't load the snapshots: the host did not answer in time"],
  ])("%s that cannot be read say why and can be retried", async (_what, route, text) => {
    let broken = true
    const good: Record<string, StubResponse> = { [REPOS]: ok({ repos: reposDefault }), [PLANS]: ok({ plans: plansDefault }), [SNAPSHOTS]: ok({ snapshots: snapshotsDefault }) }
    render("read", { [route]: () => (broken ? problem(503, "unavailable", "the host did not answer in time") : good[route]!) })
    expect(await screen.findByText(text)).toBeTruthy()
    broken = false
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }))
    await waitFor(() => expect(screen.queryByText(text)).toBeNull())
  })

  test("a read that fails after it answered says so, has Retry, and keeps what it showed", async () => {
    let fail = false
    const answer = (good: StubResponse) => () => (fail ? problem(503, "unavailable", "the host did not answer in time") : good)
    const { client } = render("admin", {
      [REPOS]: answer(ok({ repos: reposDefault })),
      [PLANS]: answer(ok({ plans: plansDefault })),
      [RUNS]: answer(ok({ runs: runsDefault, cursor: "", module: "on", plans: [] })),
      [SNAPSHOTS]: answer(ok({ snapshots: snapshotsDefault })),
      [RESTORES]: answer(ok({ restores: restoresDefault })),
    })
    const user = userEvent.setup()
    const opener = await screen.findByRole("button", { name: "View runs of databases" })
    await user.click(opener)
    const shown = [opener, screen.getByRole("button", { name: `Actions for ${reposDefault[0]!.destinationName}` })]
    shown.push(await screen.findByRole("list", { name: "Runs of databases" }))
    for (const name of ["Snapshots", "Restored copies"]) shown.push(await screen.findByRole("table", { name }))
    fail = true
    await act(() => client.invalidateQueries({ queryKey: ["resource", "h1"] }))
    const errors = ["the repositories", "the backup plans", "the runs", "the snapshots", "the restored copies"].map((what) => `Couldn't load ${what}: the host did not answer in time`)
    for (const text of errors) expect(await screen.findByText(text)).toBeTruthy()
    expect(shown.map((el) => el.isConnected)).toEqual(shown.map(() => true))
    fail = false
    for (const text of errors) await user.click(within(screen.getByText(text).closest<HTMLElement>("[role=alert]")!).getByRole("button", { name: "Retry" }))
    await waitFor(() => expect(screen.queryByText(/^Couldn't load/)).toBeNull())
  })

  test("the runs of a plan load in their place", async () => {
    render("read", { [RUNS]: () => new Promise<StubResponse>(() => {}) })
    await userEvent.setup().click(await screen.findByRole("button", { name: "View runs of databases" }))
    const runs = screen.getByRole("region", { name: "Runs of databases" })
    expect(within(runs).getByRole("status", { name: "Loading the runs" }).children.length).toBeGreaterThan(0)
  })

  test("a source of 60 characters keeps its full name in a tooltip", async () => {
    render("read", { [SNAPSHOTS]: ok({ snapshots: snapshotsWorst.slice(0, 5) }) })
    const long = snapshotsWorst.slice(0, 5).find((s) => s.kind === "files")!.source
    expect(long).toHaveLength(60)
    expect(within(await screen.findByRole("table", { name: "Snapshots" })).getByTitle(long).textContent).toBe(long)
  })

  test("200 plans keep their full names in a tooltip", async () => {
    render("read", { [PLANS]: ok({ plans: plansWorst }) })
    const table = await plansTable()
    expect(within(table).getAllByRole("row")).toHaveLength(201)
    expect(within(table).getByTitle(plansWorst[199]!.slug)).toBeTruthy()
  }, 20_000)
})
