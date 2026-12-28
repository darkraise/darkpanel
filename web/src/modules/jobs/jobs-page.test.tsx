import { cleanup, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Toaster } from "darkraise-ui/components/sonner"
import { afterEach, describe, expect, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { jobsDefault, scheduleNext } from "@/modules/m11-fixtures"
import { formatTime } from "@/lib/format"
import { EvtSource } from "@/test/evt-source"
import { makeChange, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { JobsPage } from "./jobs-page"

const BASE = "POST /api/v1/hosts/h1/actions"
const ok = (output: unknown): StubResponse => ({ body: { output } })
const refused = (detail: string): StubResponse => ({ status: 422, body: { type: "about:blank", title: detail, status: 422, detail, code: "request.invalid_input" } })

function render(scope: Scope = "admin", routes: Record<string, StubHandler> = {}, list: object = jobsDefault) {
  const calls = stubFetch({
    [`${BASE}/jobs.job.list/v1/read`]: ok(list),
    [`${BASE}/users.user.list/v1/read`]: ok({ accounts: [{ name: "backup", uid: 34 }, { name: "deploy", uid: 1000 }] }),
    "GET /api/v1/hosts/h1/modules/jobs/availability": { body: { module: "jobs", available: true, reason: null, actions: [] } },
    "GET /api/v1/hosts": { body: { hosts: [] } },
    ...routes,
  })
  renderWithProviders(
    <>
      <JobsPage hostId="h1" />
      <Toaster />
    </>,
    { hostScope: scope },
  )
  return calls
}

async function pick(slug: string, item: string) {
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: `Actions for ${slug}` }))
  await user.click(screen.getByRole("menuitem", { name: item }))
  return user
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.unstubAllEnvs()
})

describe("jobs flows", () => {
  test("the page names the host's time zone where it is not the browser's", async () => {
    vi.stubEnv("TZ", "Europe/Berlin")
    render("admin", {}, { ...jobsDefault, timeZone: "Asia/Ho_Chi_Minh" })
    expect(await screen.findByText(/^Schedules are in the host's time zone, Asia\/Ho_Chi_Minh\. Dates here are in yours, /)).toBeTruthy()
  })

  test("no zone is named where the host has the browser's", async () => {
    render("admin", {}, { ...jobsDefault, timeZone: new Intl.DateTimeFormat().resolvedOptions().timeZone })
    await screen.findByRole("table", { name: "Darkpanel jobs" })
    expect(screen.queryByText(/time zone/)).toBeNull()
  })

  test("the schedule field shows the next three runs, or the agent's error inline", async () => {
    const checked: unknown[] = []
    render("admin", {
      [`${BASE}/jobs.schedule.check/v1/read`]: (c) => {
        checked.push(c.body)
        const input = (c.body as { input: { schedule: string } }).input
        return input.schedule === "*-*-* 25:00:00" ? refused("systemd cannot read this schedule: hour 25 is out of range") : ok(scheduleNext)
      },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Add job" }))
    await user.type(screen.getByLabelText("Schedule"), "*-*-* 03:00:00")
    const runs = await screen.findByRole("list", { name: "Next runs" }, { timeout: 3000 })
    expect(within(runs).getAllByRole("listitem")).toHaveLength(3)
    await user.clear(screen.getByLabelText("Schedule"))
    await user.type(screen.getByLabelText("Schedule"), "*-*-* 25:00:00")
    expect(await screen.findByText("systemd cannot read this schedule: hour 25 is out of range", {}, { timeout: 3000 })).toBeTruthy()
    expect(screen.getByLabelText("Schedule").getAttribute("aria-invalid")).toBe("true")
    expect(screen.queryByRole("list", { name: "Next runs" })).toBeNull()
    expect(checked).toContainEqual({ input: { schedule: "*-*-* 25:00:00" } })
  })

  test("Add job plans jobs.job.create with every field", async () => {
    const plans: unknown[] = []
    render("admin", {
      [`${BASE}/jobs.schedule.check/v1/read`]: ok(scheduleNext),
      [`${BASE}/jobs.job.create/v1/plan`]: (c) => {
        plans.push(c.body)
        return { body: makePlan("jobs.job.create", { hostId: "h1" }) }
      },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Add job" }))
    await user.type(screen.getByLabelText("Name"), "Bad Name")
    expect(screen.getByText("Use lower case letters, digits and hyphens, at most 40")).toBeTruthy()
    await user.clear(screen.getByLabelText("Name"))
    await user.type(screen.getByLabelText("Name"), "nightly")
    await user.type(screen.getByLabelText("Schedule"), "0 2 * * 1-5")
    const command = screen.getByLabelText("Command")
    const note = document.getElementById(command.getAttribute("aria-describedby") ?? "")
    expect(note?.textContent).toBe("The last command decides the result. With set -e first, a failing one ends the job.")
    await user.type(command, "echo hi")
    await user.clear(screen.getByLabelText("Timeout (seconds)"))
    await user.type(screen.getByLabelText("Timeout (seconds)"), "30")
    expect(screen.getByText("Use 60 to 86400 seconds")).toBeTruthy()
    await user.clear(screen.getByLabelText("Timeout (seconds)"))
    await user.type(screen.getByLabelText("Timeout (seconds)"), "600")
    await user.click(screen.getByLabelText("Catch up a run missed while the host was off"))
    await screen.findByRole("list", { name: "Next runs" }, { timeout: 3000 })
    await user.click(screen.getByRole("button", { name: "Review change" }))
    await screen.findByRole("button", { name: "Apply" })
    expect(plans).toEqual([
      { input: { slug: "nightly", description: "", schedule: "Mon..Fri *-*-* 02:00:00", user: "root", command: "echo hi", timeoutSeconds: 600, catchUp: true, randomDelaySeconds: 0 } },
    ])
  })

  test("Review change goes on by itself when the schedule was typed last", async () => {
    let answer = () => {}
    const asked = new Promise<void>((resolve) => (answer = resolve))
    render("admin", {
      [`${BASE}/jobs.schedule.check/v1/read`]: async () => {
        await asked
        return ok(scheduleNext)
      },
      [`${BASE}/jobs.job.create/v1/plan`]: { body: makePlan("jobs.job.create", { hostId: "h1" }) },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Add job" }))
    await user.type(screen.getByLabelText("Name"), "nightly")
    await user.type(screen.getByLabelText("Command"), "echo hi")
    await user.type(screen.getByLabelText("Schedule"), "daily")
    await user.click(screen.getByRole("button", { name: "Review change" }))
    expect(screen.getByRole("button", { name: "Review change" }).getAttribute("aria-busy")).toBe("true")
    answer()
    await screen.findByRole("button", { name: "Apply" })
  })

  describe("a review that waits for the host", () => {
    async function waiting() {
      let answer = () => {}
      const asked = new Promise<void>((resolve) => (answer = resolve))
      const plans: unknown[] = []
      render("admin", {
        [`${BASE}/jobs.schedule.check/v1/read`]: async () => {
          await asked
          return ok(scheduleNext)
        },
        [`${BASE}/jobs.job.create/v1/plan`]: (c) => {
          plans.push((c.body as { input: { command: string } }).input.command)
          return { body: makePlan("jobs.job.create", { hostId: "h1" }) }
        },
      })
      const user = userEvent.setup()
      await user.click(await screen.findByRole("button", { name: "Add job" }))
      await user.type(screen.getByLabelText("Name"), "nightly")
      await user.type(screen.getByLabelText("Command"), "echo hi")
      await user.type(screen.getByLabelText("Schedule"), "daily")
      const review = screen.getByRole("button", { name: "Review change" })
      await user.click(review)
      expect(review.getAttribute("aria-busy")).toBe("true")
      return { user, answer, plans, review }
    }

    test("ends with Cancel", async () => {
      const { user, answer, plans } = await waiting()
      await user.click(screen.getByRole("button", { name: "Cancel" }))
      answer()
      await user.click(screen.getByRole("button", { name: "Add job" }))
      await user.type(screen.getByLabelText("Schedule"), "daily")
      await screen.findByRole("list", { name: "Next runs" }, { timeout: 3000 })
      expect(plans).toEqual([])
    })

    test("ends with an edit, and the next one plans what the form holds", async () => {
      const { user, answer, plans, review } = await waiting()
      await user.type(screen.getByLabelText("Command"), " there")
      answer()
      await waitFor(() => expect(review.getAttribute("aria-busy")).toBe("false"))
      await user.click(review)
      await screen.findByRole("button", { name: "Apply" })
      expect(plans).toEqual(["echo hi there"])
    })
  })

  test("a job that somebody else changed since the form was opened is not planned", async () => {
    let list = jobsDefault
    const plans: unknown[] = []
    render("admin", {
      [`${BASE}/jobs.job.list/v1/read`]: () => ok(list),
      [`${BASE}/jobs.schedule.check/v1/read`]: ok(scheduleNext),
      [`${BASE}/jobs.job.update/v1/plan`]: (c) => {
        plans.push(c.body)
        return { body: makePlan("jobs.job.update", { hostId: "h1" }) }
      },
    })
    const user = await pick("db-backup", "Edit")
    list = { ...jobsDefault, jobs: jobsDefault.jobs.map((j) => (j.slug === "db-backup" ? { ...j, description: "Changed by a colleague" } : j)) }
    await user.click(screen.getByRole("button", { name: "Review change" }))
    await user.click(await screen.findByRole("button", { name: "Load again" }))
    expect(screen.getByLabelText<HTMLInputElement>("Description").value).toBe("Changed by a colleague")
    expect(plans).toEqual([])
    await user.click(screen.getByRole("button", { name: "Review change" }))
    await screen.findByRole("button", { name: "Apply" })
    expect(plans).toHaveLength(1)
  })

  test("Run now applies jobs.job.run and gives a toast", async () => {
    const plans: unknown[] = []
    render("admin", {
      [`${BASE}/jobs.job.run/v1/plan`]: (c) => {
        plans.push(c.body)
        return { body: makePlan("jobs.job.run", { hostId: "h1" }) }
      },
      [`${BASE}/jobs.job.run/v1/apply`]: { body: makeChange("jobs.job.run", { slug: "db-backup" }, { class: "compensable" }) },
    })
    const user = await pick("db-backup", "Run now")
    await user.click(await screen.findByRole("button", { name: "Apply" }))
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe("db-backup started"))
    expect(plans).toEqual([{ input: { slug: "db-backup" } }])
  })

  test("Run now goes on to say how the run ended, and leads to its output", async () => {
    EvtSource.instances = []
    const before = jobsDefault.jobs[0]
    let job = { ...before }
    render("admin", {
      [`${BASE}/jobs.job.list/v1/read`]: () => ok({ ...jobsDefault, jobs: [job] }),
      [`${BASE}/jobs.job.run/v1/plan`]: { body: makePlan("jobs.job.run", { hostId: "h1" }) },
      [`${BASE}/jobs.job.run/v1/apply`]: () => {
        job = { ...job, running: true, lastStart: "2026-11-26T09:41:00Z" }
        return { body: makeChange("jobs.job.run", { slug: "db-backup" }, { class: "compensable" }) }
      },
    })
    const user = await pick("db-backup", "Run now")
    await user.click(await screen.findByRole("button", { name: "Apply" }))
    const dialog = screen.getByRole("dialog")
    expect(await within(dialog).findByText("Running")).toBeTruthy()
    job = { ...job, running: false, lastResult: "exit-code", exitStatus: 3 }
    expect(await within(dialog).findByText("Failed (exit 3)", {}, { timeout: 5000 })).toBeTruthy()
    await user.click(within(dialog).getByRole("button", { name: "View output" }))
    expect(await screen.findByRole("dialog", { name: "Output of db-backup" })).toBeTruthy()
    await waitFor(() => expect(follow()?.get("since")).toBe(String(Date.parse("2026-11-26T09:41:00Z") / 1000)))
  }, 10_000)

  const follow = () => {
    const url = EvtSource.instances.find((e) => e.url.includes("journal-follow"))?.url
    return url === undefined ? undefined : new URL(url, "http://localhost").searchParams
  }

  test("View output opens the job's journal from its last run on, and any time where it never ran", async () => {
    EvtSource.instances = []
    render("admin", {}, { ...jobsDefault, jobs: [jobsDefault.jobs[0], { ...jobsDefault.jobs[1], running: false, lastStart: "" }] })
    const user = await pick("db-backup", "View output")
    const sheet = await screen.findByRole("dialog", { name: "Output of db-backup" })
    expect(within(sheet).queryByLabelText("Unit")).toBeNull()
    await waitFor(() => expect(follow()?.get("unit")).toBe("darkpanel-job-db-backup.service"))
    expect(follow()?.get("since")).toBe(String(Date.parse("2026-11-26T03:00:04Z") / 1000))
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    EvtSource.instances = []
    await pick("cache-warm", "View output")
    await waitFor(() => expect(follow()?.get("unit")).toBe("darkpanel-job-cache-warm.service"))
    expect(follow()?.has("since")).toBe(false)
  })

  test("the header counts the failed jobs that are on, and each job says when it last ran", async () => {
    render("admin", {}, { ...jobsDefault, jobs: jobsDefault.jobs.map((j) => ({ ...j, enabled: true })) })
    expect(await screen.findByText("1 failed")).toBeTruthy()
    cleanup()
    render()
    expect(await screen.findByText("None failed")).toBeTruthy()
    expect(screen.getByTitle(formatTime("2026-11-26T03:00:04Z")).textContent).toMatch(/ago$/)
    expect(screen.getByTitle(formatTime("2026-11-26T09:00:00Z")).textContent).toMatch(/^Started .* ago$/)
  })

  test("Delete stands last in the menu and ends in a red Delete", async () => {
    render("admin", { [`${BASE}/jobs.job.delete/v1/plan`]: { body: makePlan("jobs.job.delete", { hostId: "h1" }) } })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Actions for db-backup" }))
    expect(screen.getAllByRole("menuitem").map((i) => i.textContent)).toEqual(["Run now", "View output", "Edit", "Disable", "Delete"])
    await user.click(screen.getByRole("menuitem", { name: "Delete" }))
    expect(await screen.findByRole("button", { name: "Delete" })).toBeTruthy()
  })

  test("a schedule that nothing can read is answered with forms that work", async () => {
    render("admin", { [`${BASE}/jobs.schedule.check/v1/read`]: refused("Failed to parse calendar specification 'every day': Invalid argument") })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Add job" }))
    await user.type(screen.getByLabelText("Schedule"), "every day")
    expect(await screen.findByText(/^This is no schedule\. Use a form such as 02:30/, {}, { timeout: 3000 })).toBeTruthy()
    await user.clear(screen.getByLabelText("Schedule"))
    await user.type(screen.getByLabelText("Schedule"), "0 0 13 * 5")
    expect(screen.getByText("This cron form cannot be read here. Use one such as Mon..Fri 04:00")).toBeTruthy()
  })

  // The agent leaves the command text out of a viewer's list
  // (internal/modules/jobs/list_test.go); the page shows what is left.
  test("a viewer's list, sent without command text, shows each job, Cron entry for each cron line and no actions", async () => {
    const list = { ...jobsDefault, jobs: jobsDefault.jobs.map((j) => ({ ...j, command: undefined })), cron: jobsDefault.cron.map((c) => ({ ...c, command: undefined })) }
    render("read", {}, list)
    const table = await screen.findByRole("table", { name: "Darkpanel jobs" })
    expect(within(table).getByText("db-backup")).toBeTruthy()
    expect(within(screen.getByRole("table", { name: "Other scheduled tasks" })).getAllByText("Cron entry")).toHaveLength(jobsDefault.cron.length)
    expect(screen.queryByRole("button", { name: /^Actions for/ })).toBeNull()
    expect(screen.queryByRole("button", { name: "Add job" })).toBeNull()
  })

  test("an admin sees each job's command, and the other scheduled tasks show their source read-only", async () => {
    render()
    expect(await screen.findByText("/usr/local/bin/pg-backup --all")).toBeTruthy()
    const other = screen.getByRole("table", { name: "Other scheduled tasks" })
    for (const t of jobsDefault.timers) expect(within(other).getByText(t.source)).toBeTruthy()
    expect(within(other).getByText("/etc/cron.d/certbot")).toBeTruthy()
    expect(within(other).queryAllByRole("button")).toHaveLength(0)
    expect(screen.getByText("Every day at 03:00")).toBeTruthy()
    expect(screen.getByText("Failed (exit 2)")).toBeTruthy()
    expect(screen.getByText("Disabled")).toBeTruthy()
  })

  test("a page that stays open shows a run of the timer, and its age grows", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      const job = { ...jobsDefault.jobs[0], running: false, enabled: true, lastResult: "", lastStart: "" }
      let answer = ok({ ...jobsDefault, jobs: [job] })
      render("admin", { [`${BASE}/jobs.job.list/v1/read`]: () => answer })
      const table = await screen.findByRole("table", { name: "Darkpanel jobs" })
      expect(within(table).getByText("Not run yet")).toBeTruthy()

      answer = ok({ ...jobsDefault, jobs: [{ ...job, lastResult: "success", lastStart: new Date().toISOString() }] })
      await vi.advanceTimersByTimeAsync(61_000)
      expect(await within(table).findByText("Succeeded")).toBeTruthy()
      await vi.advanceTimersByTimeAsync(180_000)
      expect(await within(table).findByText(/^[34] min ago$/)).toBeTruthy()

      answer = refused("the agent is offline")
      await vi.advanceTimersByTimeAsync(61_000)
      expect(await screen.findByText("Couldn't load the jobs: the agent is offline")).toBeTruthy()
      expect(within(table).getByText("Succeeded")).toBeTruthy()
    } finally {
      vi.useRealTimers()
    }
  })

  test("no jobs shows the empty state with Add job", async () => {
    render("admin", {}, { jobs: [], timers: [], cron: [] })
    expect(await screen.findByText("No Darkpanel jobs yet")).toBeTruthy()
    expect(screen.getByRole("button", { name: "Add job" })).toBeTruthy()
  })
})
