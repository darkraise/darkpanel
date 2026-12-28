import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { afterEach, describe, expect, test, vi } from "vitest"
import { formatTime } from "@/lib/format"
import { dkContainer } from "@/modules/docker/fixtures"
import { destinationsDefault, instancesDefault, plansDefault, reposDefault, reposWorst, scheduleNext, snapshotsDefault } from "@/modules/m12-fixtures"
import { makeChange, makeHost, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { BackupsPage } from "./backups-page"

const HOST = "POST /api/v1/hosts/h1/actions"
const VOLUMES = "GET /api/v1/hosts/h1/resources/docker/volumes"
const CONTAINERS = "GET /api/v1/hosts/h1/resources/docker/containers"
const INSTANCES = `${HOST}/databases.instance.list/v1/read`
const CHECK = `${HOST}/backups.schedule.check/v1/read`
const ok = (output: unknown): StubResponse => ({ body: { output } })
const problem = (status: number, code: string, detail: string): StubResponse => ({ status, body: { type: "about:blank", title: detail, status, detail, code } })
const volume = (name: string, containers: string[]) => ({ name, driver: "local", mountpoint: `/var/lib/docker/volumes/${name}/_data`, created: "2026-12-01T00:00:00Z", containers })

function render(routes: Record<string, StubHandler> = {}) {
  const planned: { action: string; input: Record<string, unknown> }[] = []
  const change = (action: string): Record<string, StubHandler> => ({
    [`${HOST}/${action}/v1/plan`]: (c) => {
      planned.push({ action, input: (c.body as { input: Record<string, unknown> }).input })
      return { body: makePlan(action, { hostId: "h1" }) }
    },
    [`${HOST}/${action}/v1/apply`]: { body: makeChange(action, null, { hostId: "h1", class: "compensable" }) },
  })
  stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost()] }),
    "POST /api/v1/actions/backups.destination.names/v1/read": ok({ destinations: destinationsDefault }),
    [`${HOST}/backups.repo.list/v1/read`]: ok({ repos: reposDefault }),
    [`${HOST}/backups.plan.list/v1/read`]: ok({ plans: plansDefault }),
    [`${HOST}/backups.snapshot.list/v1/read`]: ok({ snapshots: snapshotsDefault }),
    [`${HOST}/backups.restore.list/v1/read`]: ok({ restores: [] }),
    [CHECK]: ok(scheduleNext),
    [VOLUMES]: { body: { volumes: [volume("grafana_data", ["grafana"]), volume("shop_uploads", ["shop-web-1", "shop-worker-1"]), volume("spare", [])] } },
    [CONTAINERS]: { body: { containers: [["grafana", "running"], ["grafana-old", "exited"], ["report", "created"], ["loops", "restarting"], ["frozen", "paused"], ["shop-web-1", "running"], ["shop-worker-1", "running"]].map(([name, state]) => dkContainer({ id: name, name, state })) } },
    [INSTANCES]: ok(instancesDefault),
    "GET /api/v1/hosts/h1/modules/backups/availability": { body: { module: "backups", available: true, reason: null, actions: [] } },
    "GET /api/v1/changes/c1": { body: makeChange("backups.plan.create", null, { hostId: "h1", class: "compensable" }) },
    ...change("backups.plan.create"),
    ...change("backups.plan.update"),
    ...routes,
  })
  renderWithProviders(
    <>
      <BackupsPage hostId="h1" />
      <Toaster />
    </>,
  )
  return planned
}

async function add(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole("button", { name: "Add plan" }))
  return screen.findByRole("dialog", { name: /^Add a backup plan on/ })
}

async function edit(user: ReturnType<typeof userEvent.setup>, slug: string) {
  await user.click(await screen.findByRole("button", { name: `Actions for ${slug}` }))
  await user.click(screen.getByRole("menuitem", { name: "Edit" }))
  return screen.findByRole("dialog", { name: `Edit ${slug}` })
}

const review = (user: ReturnType<typeof userEvent.setup>) => user.click(screen.getByRole("button", { name: "Review change" }))
const nextRuns = () => screen.findByText(`Next runs: ${scheduleNext.next.map((t) => formatTime(t)).join("; ")}`)

afterEach(() => {
  toast.dismiss()
  vi.unstubAllGlobals()
})

describe("a new plan", () => {
  test("says the delay that the host gives a plan with a short schedule", async () => {
    render({ [CHECK]: ok({ ...scheduleNext, defaultDelaySeconds: 600 }) })
    await add(userEvent.setup())
    await nextRuns()
    expect(screen.getByText("Each starts up to 10 minutes later.")).toBeTruthy()
  })

  test("takes paths, a volume whose containers stop, a database and the agent's defaults", async () => {
    const planned = render()
    const user = userEvent.setup()
    await add(user)
    await nextRuns()
    expect(screen.getByText("Each starts up to 1 hour later.")).toBeTruthy()
    await user.type(screen.getByLabelText("Name"), "nightly")
    await user.type(screen.getByLabelText("Paths"), "/etc{Enter}  /srv/www  {Enter}")
    await user.click(await screen.findByRole("checkbox", { name: "shop_uploads" }))
    await user.click(screen.getByRole("switch", { name: "Stop containers while reading shop_uploads" }))
    expect(screen.getByText("Stops shop-web-1 and shop-worker-1 for the read, then starts them again. The review says when that is not possible.")).toBeTruthy()
    await user.click(await screen.findByRole("checkbox", { name: "shop-db, every database" }))
    await user.type(screen.getByLabelText("Excludes"), "*.tmp{Enter}/srv/www/a, b")
    await review(user)
    await user.click(await screen.findByRole("button", { name: "Apply" }))
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe("nightly added"))
    expect(planned).toEqual([
      {
        action: "backups.plan.create",
        input: {
          slug: "nightly",
          repo: "dst-01",
          sources: { paths: ["/etc", "/srv/www"], volumes: [{ name: "shop_uploads", stopContainers: true }], instances: ["shop-db"] },
          excludes: ["*.tmp", "/srv/www/a, b"],
          schedule: "daily",
          retention: { last: 0, hourly: 0, daily: 7, weekly: 4, monthly: 6, yearly: 0 },
          timeoutSeconds: 21600,
        },
      },
    ])
    await screen.findByTestId("change-done")
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  }, 20_000)

  test("a stop switch names what it stops, one container or none", async () => {
    render({ [VOLUMES]: { body: { volumes: [volume("grafana_data", ["grafana", "grafana-old"]), volume("reports", ["grafana-old", "report"]), volume("spare", []), volume("up", ["frozen", "loops"])] } } })
    const user = userEvent.setup()
    await add(user)
    expect(screen.queryByRole("switch")).toBeNull()
    for (const [name, note] of [
      ["grafana_data", "Stops grafana for the read, then starts it again. The review says when that is not possible."],
      ["reports", "No running container uses it now."],
      ["spare", "No container uses it now."],
      ["up", "Stops frozen and loops for the read, then starts them again. The review says when that is not possible."],
    ] as const) {
      await user.click(await screen.findByRole("checkbox", { name }))
      const stop = screen.getByRole("switch", { name: `Stop containers while reading ${name}` })
      expect(screen.queryByText(note)).toBeNull()
      await user.click(stop)
      expect(document.getElementById(stop.getAttribute("aria-describedby")!)?.textContent).toBe(note)
    }
  })

  test("a volume without a name says whose it is", async () => {
    const [used, spare] = ["0a".repeat(32), "0b".repeat(32)]
    render({ [VOLUMES]: { body: { volumes: [volume(used, ["blog-web-1"]), volume(spare, []), volume("named", ["blog-db-1"])] } } })
    const user = userEvent.setup()
    await add(user)
    const said = async (name: string) => {
      const box = await screen.findByRole("checkbox", { name })
      return document.getElementById(box.getAttribute("aria-describedby") ?? "")?.textContent
    }
    expect(await said(used.slice(0, 12))).toBe("An unnamed volume of blog-web-1.")
    const shown = () => within(screen.getByRole("group", { name: "Volumes" })).getAllByRole("checkbox").map((b) => screen.getByText((_, el) => el?.getAttribute("for") === b.id).textContent)
    expect(shown()).toEqual(["named", used.slice(0, 12)])
    await user.click(screen.getByRole("button", { name: "Show 1 unnamed volume that is not in use" }))
    expect(shown()).toEqual(["named", used.slice(0, 12), spare.slice(0, 12)])
    expect(await said(spare.slice(0, 12))).toBe("An unnamed volume that no container uses now.")
    expect(await said("named")).toBeUndefined()
  })

  test.each([["volumes", VOLUMES], ["containers", CONTAINERS]])("without the host's %s a stop switch still says what it does", async (_, route) => {
    render({
      [`${HOST}/backups.plan.list/v1/read`]: ok({ plans: [{ ...plansDefault[0], sources: { paths: [], volumes: [{ name: "shop_uploads", stopContainers: true }], instances: [] } }] }),
      [route]: problem(503, "docker.engine_unavailable", "the Docker Engine cannot be reached"),
    })
    const form = await edit(userEvent.setup(), "nightly-files")
    await nextRuns()
    const stop = within(form).getByRole("switch", { name: "Stop containers while reading shop_uploads" })
    await waitFor(() => expect(document.getElementById(stop.getAttribute("aria-describedby")!)?.textContent).toBe("Stops the running containers that use it, then starts them again. The review says when that is not possible."))
  })

  test("says what is missing at its field and moves to the first one", async () => {
    const planned = render()
    const user = userEvent.setup()
    await add(user)
    await nextRuns()
    await user.clear(screen.getByLabelText("Daily"))
    await user.clear(screen.getByLabelText("Timeout (minutes)"))
    await user.type(screen.getByLabelText("Timeout (minutes)"), "5")
    await review(user)
    expect(screen.getByText("Enter a name")).toBeTruthy()
    expect(screen.getByText("Add at least one path, volume or database instance")).toBeTruthy()
    expect(screen.getByText("Use whole numbers from 0 to 10000")).toBeTruthy()
    expect(screen.getByText("Use 10 to 1440 minutes")).toBeTruthy()
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Name")))
    await user.type(screen.getByLabelText("Name"), "Nightly")
    expect(screen.getByText("Use lower case letters, digits and hyphens, at most 40")).toBeTruthy()
    await user.type(screen.getByLabelText("Paths"), "etc")
    expect(screen.getByText("Use absolute paths, one on each line")).toBeTruthy()
    await user.type(screen.getByLabelText("Daily"), "0")
    for (const period of ["Weekly", "Monthly"]) {
      await user.clear(screen.getByLabelText(period))
      await user.type(screen.getByLabelText(period), "0")
    }
    expect(screen.getByText("Keep at least one snapshot")).toBeTruthy()
    expect(planned).toEqual([])
  }, 20_000)

  test("a schedule of cron is sent as systemd writes it, and one without such a reading not at all", async () => {
    const planned = render()
    const user = userEvent.setup()
    await add(user)
    const field = screen.getByLabelText("Schedule")
    await user.clear(field)
    await user.type(field, "0 2 * * 1-5")
    expect(await screen.findByText("Saved as Mon..Fri *-*-* 02:00:00")).toBeTruthy()
    await user.type(field, "x")
    expect(await screen.findByText("This cron form cannot be read here. Use one such as Mon..Fri 04:00")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "Review change" }))
    expect(planned).toEqual([])
  })

  test("a schedule systemd cannot read shows its error and cannot be reviewed", async () => {
    const planned = render({
      [CHECK]: (c) => ((c.body as { input: { schedule: string } }).input.schedule === "*-*-* 25:30" ? problem(400, "request.invalid_input", "systemd cannot read this schedule: hour 25 is out of range") : ok(scheduleNext)),
    })
    const user = userEvent.setup()
    await add(user)
    await nextRuns()
    const field = screen.getByLabelText("Schedule")
    await user.clear(field)
    await user.type(field, "*-*-* 25:30")
    expect(await screen.findByText("systemd cannot read this schedule: hour 25 is out of range")).toBeTruthy()
    expect(field.getAttribute("aria-invalid")).toBe("true")
    await user.type(screen.getByLabelText("Name"), "nightly")
    await user.type(screen.getByLabelText("Paths"), "/etc")
    await user.click(screen.getByRole("button", { name: "Review change" }))
    await waitFor(() => expect(document.activeElement).toBe(field))
    expect(planned).toEqual([])
  }, 20_000)

  test("a schedule the host could not check does not hold the plan up", async () => {
    const planned = render({ [CHECK]: problem(503, "unavailable", "the host did not answer in time") })
    const user = userEvent.setup()
    await add(user)
    expect(await screen.findByText("Couldn't check the schedule: the host did not answer in time")).toBeTruthy()
    expect(screen.getByLabelText("Schedule").getAttribute("aria-invalid")).toBe("false")
    await user.type(screen.getByLabelText("Name"), "etc")
    await user.type(screen.getByLabelText("Paths"), "/etc")
    await review(user)
    await screen.findByRole("button", { name: "Apply" })
    expect(planned[0]!.input.schedule).toBe("daily")
  }, 20_000)

  test("a refused plan gives the form back as it was typed", async () => {
    render({ [`${HOST}/backups.plan.create/v1/plan`]: problem(400, "request.invalid_input", "No such path on this host: /nope") })
    const user = userEvent.setup()
    await add(user)
    await nextRuns()
    await user.type(screen.getByLabelText("Name"), "nightly")
    await user.type(screen.getByLabelText("Paths"), "/nope")
    await review(user)
    expect(await screen.findByText("No such path on this host: /nope")).toBeTruthy()
    await user.keyboard("{Escape}")
    const back = await screen.findByRole("dialog", { name: /^Add a backup plan on/ })
    expect((within(back).getByLabelText("Paths") as HTMLTextAreaElement).value).toBe("/nope")
    await waitFor(() => expect(document.activeElement).toBe(within(back).getByRole("button", { name: "Review change" })))
  }, 20_000)

  test("without Docker a plan of paths can still be made", async () => {
    let up = false
    const planned = render({
      [VOLUMES]: () => (up ? { body: { volumes: [volume("spare", [])] } } : problem(503, "docker.engine_unavailable", "the Docker Engine cannot be reached")),
      [INSTANCES]: problem(409, "module.unavailable", "Docker is not installed"),
    })
    const user = userEvent.setup()
    await add(user)
    await nextRuns()
    expect(await screen.findByText("Couldn't load the volumes: the Docker Engine cannot be reached")).toBeTruthy()
    expect(await screen.findByText("Couldn't load the database instances: Docker is not installed")).toBeTruthy()
    await user.type(screen.getByLabelText("Name"), "etc")
    await user.type(screen.getByLabelText("Paths"), "/etc")
    up = true
    await user.click(screen.getAllByRole("button", { name: "Retry" })[0]!)
    expect(await screen.findByRole("checkbox", { name: "spare" })).toBeTruthy()
    await review(user)
    await screen.findByRole("button", { name: "Apply" })
    expect(planned[0]!.input.sources).toEqual({ paths: ["/etc"], volumes: [], instances: [] })
  }, 20_000)

  test("a host with nothing in Docker says so, and one repository needs no pick", async () => {
    render({ [VOLUMES]: { body: { volumes: [] } }, [INSTANCES]: ok({ ...instancesDefault, instances: [] }) })
    await add(userEvent.setup())
    expect(await screen.findByText("No Docker volume on this host.")).toBeTruthy()
    expect(await screen.findByText("No managed database instance on this host.")).toBeTruthy()
    expect(within(screen.getByRole("dialog")).queryByRole("combobox")).toBeNull()
  })

  test("with more repositories the plan goes into the one picked", async () => {
    const planned = render({ [`${HOST}/backups.repo.list/v1/read`]: ok({ repos: reposWorst }) })
    const user = userEvent.setup()
    const form = await add(user)
    await nextRuns()
    const repository = within(form).getByRole("combobox", { name: "Repository" })
    await user.click(repository)
    await user.click(await screen.findByRole("option", { name: /^Storage box/ }))
    // The select takes focus back a tick after it closes; text typed before that is lost.
    await waitFor(() => expect(document.activeElement).toBe(repository))
    await user.type(screen.getByLabelText("Name"), "etc")
    await user.type(screen.getByLabelText("Paths"), "/etc")
    await review(user)
    await screen.findByRole("button", { name: "Apply" })
    expect(planned[0]!.input.repo).toBe("dst-03")
  }, 20_000)
})

describe("editing a plan", () => {
  test("keeps what the form does not show and what was not touched", async () => {
    const planned = render({
      [`${HOST}/backups.plan.list/v1/read`]: ok({ plans: [{ ...plansDefault[0], timeoutSeconds: 700 }] }),
      [`${HOST}/backups.plan.update/v1/apply`]: { body: makeChange("backups.plan.update", null, { hostId: "h1", class: "compensable" }) },
    })
    const user = userEvent.setup()
    const form = await edit(user, "nightly-files")
    await nextRuns()
    expect((within(form).getByLabelText("Name") as HTMLInputElement).disabled).toBe(true)
    expect(within(form).getByText("Each starts up to 15 minutes later.")).toBeTruthy()
    await user.clear(within(form).getByLabelText("Weekly"))
    await user.type(within(form).getByLabelText("Weekly"), "8")
    await review(user)
    await user.click(await screen.findByRole("button", { name: "Apply" }))
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe("nightly-files saved"))
    expect(planned).toEqual([
      {
        action: "backups.plan.update",
        input: {
          slug: "nightly-files",
          repo: "dst-01",
          sources: { paths: ["/etc", "/srv/www"], volumes: [{ name: "shop_uploads", stopContainers: false }], instances: [] },
          excludes: ["*.tmp", "/srv/www/cache"],
          schedule: "*-*-* 02:30",
          retention: { last: 0, hourly: 0, daily: 7, weekly: 8, monthly: 6, yearly: 0 },
          timeoutSeconds: 700,
          randomDelaySeconds: 900,
        },
      },
    ])
  }, 20_000)

  test("says which snapshots a run removes, and warns when a number goes down", async () => {
    render()
    const user = userEvent.setup()
    const form = await edit(user, "nightly-files")
    const keep = within(form).getByRole("group", { name: "Keep" })
    expect(document.getElementById(keep.getAttribute("aria-describedby")!)?.textContent).toBe("A run removes only snapshots this plan took of the same sources. Others stay until you remove them.")
    const type = async (period: string, value: string) => {
      await user.clear(within(keep).getByLabelText(period))
      await user.type(within(keep).getByLabelText(period), value)
    }
    await type("Weekly", "8")
    expect(within(keep).queryByRole("status")).toBeNull()
    await type("Daily", "3")
    expect(within(keep).getByRole("status").textContent).toBe("The next run removes what this no longer keeps. An undo does not bring it back.")
    await type("Daily", "7")
    expect(within(keep).queryByRole("status")).toBeNull()
    await user.clear(within(keep).getByLabelText("Monthly"))
    expect(within(keep).queryByRole("status")).toBeNull()
    expect(within(keep).getByText("Use whole numbers from 0 to 10000")).toBeTruthy()
  }, 20_000)

  test("a source the host no longer has stays listed until it is unpicked", async () => {
    const planned = render({
      [`${HOST}/backups.plan.list/v1/read`]: ok({ plans: [{ ...plansDefault[0], sources: { paths: ["/etc"], volumes: [{ name: "old_data" }], instances: ["legacy"] } }] }),
    })
    const user = userEvent.setup()
    await edit(user, "nightly-files")
    await nextRuns()
    const gone = await screen.findByRole("checkbox", { name: "old_data" })
    expect(await screen.findByText("Not on this host now.")).toBeTruthy()
    await user.click(gone)
    await user.click(await screen.findByRole("checkbox", { name: "legacy, not on this host now" }))
    await review(user)
    await screen.findByRole("button", { name: "Apply" })
    expect(planned[0]!.input.sources).toEqual({ paths: ["/etc"], volumes: [], instances: [] })
  }, 20_000)
})
