import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { Route, Routes } from "react-router"
import { afterEach, describe, expect, test, vi } from "vitest"
import { changeQueryKey } from "@/api/client"
import type { Change } from "@/api/types"
import { plansDefault, reposDefault, restoreCopyResult, restoreEmptyViewsResult, restoreFailures, restoreInplaceResult, restoreNewDatabaseResult, restoreNoSpace, restoreRefusals, restoresDefault, snapshotLs, snapshotsDefault, snapshotsIncomplete, snapshotsRebuilt, snapshotsRefused, snapshotsShared } from "@/modules/m12-fixtures"
import { makeChange, makeHost, makePlan, renderWithProviders, stubFetch, type FetchCall, type StubHandler, type StubResponse } from "@/test/utils"
import BackupsRoutes from "./routes"

const HOST = "POST /api/v1/hosts/h1/actions"
const ok = (output: unknown): StubResponse => ({ body: { output } })
const problem = (status: number, code: string, detail: string, path?: string): StubResponse => ({
  status,
  body: { type: "about:blank", title: detail, status, detail, code, ...(path !== undefined && { errors: [{ path, message: detail }] }) },
})
type User = ReturnType<typeof userEvent.setup>

interface Rig {
  user: User
  calls: FetchCall[]
  planned: { action: string; input: unknown }[]
  applied: unknown[]
  // finish ends the restore the page applied.
  finish: (over: Partial<Change>) => Promise<void>
}

function setup(routes: Record<string, StubHandler> = {}, route = "/hosts/h1/backups", scope: "admin" | "operate" = "admin"): Rig {
  const planned: Rig["planned"] = []
  const applied: unknown[] = []
  let change = makeChange("backups.restore.copy", null, { hostId: "h1", state: "applying" })
  const answers: Record<string, StubHandler> = { "GET /api/v1/changes/c1": () => ({ body: change }) }
  for (const action of ["backups.restore.copy", "backups.restore.inplace", "backups.restore.delete"]) {
    answers[`${HOST}/${action}/v1/plan`] = (c) => {
      const { input } = c.body as { input: { newName?: string } }
      planned.push({ action, input })
      return { body: makePlan(action, { hostId: "h1", confirmation: action === "backups.restore.inplace" ? (input.newName ?? "nightly-files") : action === "backups.restore.delete" ? restoreCopyResult.id : null }) }
    }
    answers[`${HOST}/${action}/v1/apply`] = (c) => {
      applied.push(c.body)
      change = { ...change, action }
      return { status: 202, body: change }
    }
  }
  const calls = stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost()] }),
    "POST /api/v1/actions/backups.destination.names/v1/read": ok({ destinations: [] }),
    [`${HOST}/backups.repo.list/v1/read`]: ok({ repos: reposDefault }),
    [`${HOST}/backups.plan.list/v1/read`]: ok({ plans: plansDefault }),
    [`${HOST}/backups.snapshot.list/v1/read`]: ok({ snapshots: snapshotsDefault }),
    [`${HOST}/backups.snapshot.ls/v1/read`]: ok(snapshotLs),
    [`${HOST}/backups.restore.list/v1/read`]: ok({ restores: restoresDefault }),
    "GET /api/v1/hosts/h1/modules/backups/availability": { body: { module: "backups", available: true, reason: null, actions: [] } },
    ...answers,
    ...routes,
  })
  const { client } = renderWithProviders(
    <>
      <Routes>
        <Route path="/hosts/:hostId/backups/*" element={<BackupsRoutes hostId="h1" />} />
      </Routes>
      <Toaster />
    </>,
    { path: route, hostScope: scope },
  )
  const finish = async (over: Partial<Change>) => {
    change = { ...change, state: "completed", ...over }
    await act(() => client.invalidateQueries({ queryKey: changeQueryKey("c1") }))
  }
  return { user: userEvent.setup(), calls, planned, applied, finish }
}

async function restore(user: User, id: string) {
  await user.click(await screen.findByRole("button", { name: `Restore snapshot ${id}` }))
  return screen.findByRole("dialog", { name: "Restore a snapshot" })
}

const review = (user: User) => user.click(screen.getByRole("button", { name: "Review change" }))

async function apply(user: User, phrase?: string) {
  if (phrase !== undefined) await user.type(await screen.findByLabelText(`Type ${phrase} to confirm`), phrase)
  const button = await screen.findByRole("button", { name: /^(Apply|Restore|Delete)$/ })
  await waitFor(() => expect(button.hasAttribute("disabled")).toBe(false))
  await user.click(button)
}

const mode = (name: string) => screen.getByRole("radio", { name })
const toasted = () => document.querySelector(".dr-toast")?.textContent ?? ""

afterEach(() => {
  toast.dismiss()
  vi.unstubAllGlobals()
})

describe("a copy", () => {
  test("is the mode it opens on, and its result names the folder", async () => {
    const { user, planned, finish } = setup()
    const form = await restore(user, "a81d33e0")
    expect(within(form).getByText("Files /etc, /srv/www")).toBeTruthy()
    expect(mode("Restore a copy").getAttribute("aria-checked")).toBe("true")
    expect(within(form).queryByText(/authenticator code/)).toBeNull()
    await user.type(screen.getByLabelText("Paths to restore"), "/srv/www/shop/config{Enter}  /etc/hosts {Enter}/etc/hosts")
    await review(user)
    await apply(user)
    expect(planned).toEqual([{ action: "backups.restore.copy", input: { repo: "dst-01", snapshot: "a81d33e0f2c4", paths: ["/srv/www/shop/config", "/etc/hosts"] } }])
    const progress = await screen.findByRole("dialog", { name: "Restoring a copy" })
    expect(within(progress).getByText("You can close this dialog. The restore goes on; while this page is open, a message tells how it ends.")).toBeTruthy()
    await finish({ output: restoreCopyResult })
    const result = await screen.findByRole("dialog", { name: "Restored a copy" })
    expect(within(result).getByRole("status").textContent).toBe("Restored")
    expect(within(result).getByText(restoreCopyResult.path)).toBeTruthy()
    await user.click(within(result).getByRole("button", { name: "Done" }))
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  }, 20_000)

  test("without a path is of the whole snapshot", async () => {
    const { user, planned } = setup()
    await restore(user, "4f9c2a1b")
    expect(screen.queryByLabelText("Paths to restore")).toBeNull()
    await review(user)
    await screen.findByRole("button", { name: "Apply" })
    expect(planned[0]!.input).toEqual({ repo: "dst-01", snapshot: "4f9c2a1b7d55" })
  })

  test("that has no room says so in words", async () => {
    const { user, finish } = setup()
    await restore(user, "a81d33e0")
    await review(user)
    await apply(user)
    await screen.findByRole("dialog", { name: "Restoring a copy" })
    await finish({ state: "failed", error: { code: restoreNoSpace.code, message: restoreNoSpace.detail } })
    const alert = await screen.findByRole("alert")
    expect(alert.textContent).toContain("Not enough space")
    expect(alert.textContent).toContain(restoreNoSpace.detail)
    expect(screen.getByText("Files /etc, /srv/www")).toBeTruthy()
  }, 20_000)

  test("goes on when its dialog is closed, and a toast tells its end", async () => {
    const { user, calls, finish } = setup()
    await restore(user, "a81d33e0")
    await review(user)
    await apply(user)
    await screen.findByRole("dialog", { name: "Restoring a copy" })
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    const lists = () => calls.filter((c) => c.path.includes("backups.restore.list")).length
    const before = lists()
    await finish({ output: restoreCopyResult })
    await waitFor(() => expect(toasted()).toContain("Restored a copy"))
    expect(toasted()).toContain(restoreCopyResult.path)
    await waitFor(() => expect(lists()).toBeGreaterThan(before))
  }, 20_000)

  test("counts the minutes it runs", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      setup()
      const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
      await restore(user, "a81d33e0")
      await review(user)
      await apply(user)
      await screen.findByRole("dialog", { name: "Restoring a copy" })
      act(() => vi.advanceTimersByTime(3 * 60_000 + 10_000))
      expect(screen.getByText("Restoring: 3 min so far")).toBeTruthy()
    } finally {
      vi.useRealTimers()
    }
  }, 20_000)
})

describe("in place", () => {
  test("says what is overwritten, asks the code before the plan and then the plan's name", async () => {
    let elevated = false
    const plans: unknown[] = []
    const { user, applied, finish } = setup({
      [`${HOST}/backups.restore.inplace/v1/plan`]: (c) => {
        if (!elevated) return problem(403, "auth.step_up_required", "Enter a code")
        plans.push((c.body as { input: unknown }).input)
        return { body: makePlan("backups.restore.inplace", { hostId: "h1", confirmation: "nightly-files", diff: [{ op: "~", text: "/srv/www/shop is overwritten" }] }) }
      },
      "POST /api/v1/auth/step-up": () => {
        elevated = true
        return { body: { elevatedUntil: "2099-01-01T00:00:00Z" } }
      },
    })
    const form = await restore(user, "a81d33e0")
    await user.click(mode("Restore in place"))
    const warning = within(form).getByText("These files are overwritten").parentElement!
    expect(warning.textContent).toContain("/etc, /srv/www")
    expect(warning.textContent).toContain("Containers that use them keep running; the review names those that can write there.")
    expect(warning.textContent).toContain("It cannot be undone: that snapshot is the way back.")
    await user.type(screen.getByLabelText("Paths to restore"), "/srv/www/shop")
    expect(warning.textContent).not.toContain("/etc")
    expect(within(form).getByText("Restoring in place asks for your authenticator code first.")).toBeTruthy()
    await review(user)
    const code = await screen.findByLabelText("Authenticator code")
    expect(plans).toEqual([])
    await user.type(code, "123456")
    if (!elevated) await user.keyboard("{Enter}")
    await screen.findByText("/srv/www/shop is overwritten")
    expect(screen.getByRole("button", { name: "Restore" }).hasAttribute("disabled")).toBe(true)
    await apply(user, "nightly-files")
    expect(plans).toEqual([{ repo: "dst-01", snapshot: "a81d33e0f2c4", kind: "files", paths: ["/srv/www/shop"] }])
    expect(applied[0]).toMatchObject({ confirmation: "nightly-files" })
    await screen.findByRole("dialog", { name: "Restoring in place" })
    await finish({ output: restoreInplaceResult })
    expect(await screen.findByText("Pre-restore snapshot 9e7b1c04 holds the replaced files.")).toBeTruthy()
  }, 20_000)

  test("a cancelled code leaves the form as it was", async () => {
    const { user } = setup({ [`${HOST}/backups.restore.inplace/v1/plan`]: problem(403, "auth.step_up_required", "Enter a code") })
    await restore(user, "a81d33e0")
    await user.click(mode("Restore in place"))
    await review(user)
    await screen.findByLabelText("Authenticator code")
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByLabelText("Authenticator code")).toBeNull())
    expect(mode("Restore in place").getAttribute("aria-checked")).toBe("true")
    expect(screen.queryByText("Enter a code")).toBeNull()
  }, 20_000)

  test("a volume is restored whole", async () => {
    const { user, planned } = setup()
    const form = await restore(user, "c02e9f17")
    expect(within(form).getByText("Volume shop_uploads")).toBeTruthy()
    await user.click(mode("Restore in place"))
    expect(within(form).getByText("Volume shop_uploads is replaced")).toBeTruthy()
    expect(screen.queryByLabelText("Paths to restore")).toBeNull()
    await review(user)
    await screen.findByRole("button", { name: "Restore" })
    expect(planned[0]!.input).toEqual({ repo: "dst-01", snapshot: "c02e9f17b8a1", kind: "volume" })
  })

  test("a folder of a volume is told that the whole volume is replaced", async () => {
    const volume = snapshotsDefault.find((s) => s.kind === "volume")!
    const { user } = setup()
    const form = await restore(user, volume.id.slice(0, 8))
    await user.type(within(form).getByLabelText("Paths to restore"), "/2026/12")
    await user.click(mode("Restore in place"))
    expect(within(form).getByText("The whole volume, not only /2026/12: a part is restored alone only as a copy.")).toBeTruthy()
  })

  test("a database goes over itself, or into a new one, which nothing calls overwritten", async () => {
    const { user, planned, finish } = setup()
    const form = await restore(user, "4f9c2a1b")
    await user.click(mode("Restore in place"))
    const warning = within(form).getByText("Database shop on shop-db is overwritten").parentElement!
    for (const text of ["Tables in the dump lose what was added to them since, such as indexes and triggers.", "Tables and other objects that are not in the dump stay.", "The review names partitions that do not."]) {
      expect(within(warning).getByText(text)).toBeTruthy()
    }
    expect(screen.queryByLabelText("New database name")).toBeNull()
    expect(screen.getAllByRole("radio").map((r) => r.getAttribute("aria-label"))).toEqual(["Restore a copy", "Restore into a new database", "Restore in place"])
    await user.click(mode("Restore into a new database"))
    expect(within(form).queryByText("Database shop on shop-db is overwritten")).toBeNull()
    await user.type(screen.getByLabelText("New database name"), "Shop")
    expect(within(form).getByText("Use lower case letters, digits and underscores, at most 63")).toBeTruthy()
    await user.clear(screen.getByLabelText("New database name"))
    await user.type(screen.getByLabelText("New database name"), "shop")
    const taken = "shop is the original database. Pick another name, or choose Restore in place."
    expect(within(form).queryByText(taken)).toBeNull()
    await user.click(screen.getByRole("button", { name: "Review change" }))
    expect(await within(form).findByText(taken)).toBeTruthy()
    expect(planned).toEqual([])
    await user.type(screen.getByLabelText("New database name"), "_restored")
    expect(within(form).getByText("Restoring into a new database asks for your authenticator code first.")).toBeTruthy()
    await review(user)
    await apply(user, "shop_restored")
    expect(planned[0]!.input).toEqual({ repo: "dst-01", snapshot: "4f9c2a1b7d55", kind: "database", newName: "shop_restored" })
    await screen.findByRole("dialog", { name: "Restoring into a new database" })
    await finish({ output: restoreNewDatabaseResult })
    const result = await screen.findByRole("dialog", { name: "Restored into a new database" })
    expect(within(result).getByText("shop-db/shop_restored")).toBeTruthy()
  }, 20_000)
})

test("a plan of other paths than those that stand there is not shown", async () => {
  let answer: (r: StubResponse) => void = () => {}
  const { user } = setup({ [`${HOST}/backups.restore.copy/v1/plan`]: () => new Promise<StubResponse>((resolve) => (answer = resolve)) })
  await restore(user, "a81d33e0")
  await review(user)
  await waitFor(() => expect(screen.getByRole("button", { name: "Review change" }).getAttribute("aria-busy")).toBe("true"))
  await user.type(screen.getByLabelText("Paths to restore"), "/srv/www")
  await act(async () => answer({ body: makePlan("backups.restore.copy", { hostId: "h1" }) }))
  expect(screen.queryByRole("button", { name: "Apply" })).toBeNull()
  expect(screen.getByRole("button", { name: "Review change" }).getAttribute("aria-busy")).toBe("false")
})

test("a snapshot of another host is told as such", async () => {
  const { user } = setup({ [`${HOST}/backups.snapshot.list/v1/read`]: ok({ snapshots: snapshotsShared }) })
  let form = await restore(user, "a81d33e0")
  expect(within(form).queryByText("Host")).toBeNull()
  await user.keyboard("{Escape}")
  form = await restore(user, "e3b0c442")
  expect(within(form).getByText("Host").nextElementSibling?.textContent).toBe("Another one, or this one before it was enrolled anew")
})

test("a snapshot from before a restore is told from a backup", async () => {
  const { user } = setup()
  let form = await restore(user, "9e7b1c04")
  expect(within(form).getByText("Pre-restore").nextElementSibling?.textContent).toBe("The state just before a restore, not a backup of plan nightly-files")
  await user.keyboard("{Escape}")
  form = await restore(user, "a81d33e0")
  expect(within(form).queryByText("Pre-restore")).toBeNull()
})

test("a snapshot that lacks files says so, and what a volume loses by it", async () => {
  const { user } = setup({ [`${HOST}/backups.snapshot.list/v1/read`]: ok({ snapshots: snapshotsIncomplete }) })
  let form = await restore(user, "5c0d7e21")
  expect(within(form).queryByText("Incomplete snapshot")).toBeNull()
  await user.keyboard("{Escape}")
  form = await restore(user, "c02e9f17")
  const warning = within(form).getByText("Incomplete snapshot").parentElement!
  expect(warning.textContent).toContain("It lacks files that restic could not read, or a container used the volume meanwhile.")
  await user.click(mode("Restore in place"))
  expect(within(form).getByText("Files the snapshot does not hold are deleted, also those restic could not read.")).toBeTruthy()
})

describe("an unconfirmed dump", () => {
  const rebuilt = { [`${HOST}/backups.snapshot.list/v1/read`]: ok({ snapshots: snapshotsRebuilt }) }

  test("of a database goes into a new database only, and a refused name shows at its field", async () => {
    const { user } = setup({ ...rebuilt, [`${HOST}/backups.restore.inplace/v1/plan`]: problem(400, "request.invalid_input", "instance shop-db already has a database shop", "/newName") })
    const form = await restore(user, "4f9c2a1b")
    const notice = within(form).getByText("Not confirmed complete").parentElement!
    for (const text of ["If it was cut short, the new database lacks data.", "PostgreSQL's restore then says so, MySQL's may not."]) expect(within(notice).getByText(text)).toBeTruthy()
    expect(screen.getAllByRole("radio").map((r) => r.getAttribute("aria-label"))).toEqual(["Restore a copy", "Restore into a new database"])
    await user.click(mode("Restore into a new database"))
    await review(user)
    const name = screen.getByLabelText("New database name")
    expect(within(form).getByText("Enter a name")).toBeTruthy()
    await waitFor(() => expect(document.activeElement).toBe(name))
    await user.type(name, "shop")
    await review(user)
    expect(await within(form).findByText("instance shop-db already has a database shop")).toBeTruthy()
    expect(name.getAttribute("aria-invalid")).toBe("true")
    expect(document.getElementById(name.getAttribute("aria-describedby")!)?.textContent).toBe("instance shop-db already has a database shop")
    await user.type(name, "_old")
    expect(name.getAttribute("aria-invalid")).toBe("false")
  }, 20_000)

  test("of users and grants is restored only as a copy", async () => {
    const { user } = setup(rebuilt)
    const form = await restore(user, "7d20b6ce")
    expect(within(form).getByText(/so it is restored only as a copy\./)).toBeTruthy()
    expect(screen.queryByRole("radio")).toBeNull()
  })
})

const SHOP = "4f9c2a1b"
const INPLACE = `${HOST}/backups.restore.inplace/v1/plan`
const SNAPSHOTS = `${HOST}/backups.snapshot.list/v1/read`
const hang = () => new Promise<StubResponse>(() => {})
const refusal = (body: { status: number }): StubResponse => ({ status: body.status, body })
const planned = (): StubResponse => ({ body: makePlan("backups.restore.inplace", { hostId: "h1", confirmation: "nightly-files" }) })

// refused is the alert of what was refused or failed; what is overwritten is told
// in one too.
const refused = () => document.querySelector<HTMLElement>("[role=alert][data-variant=destructive]")
const findRefused = () => waitFor(() => refused() ?? expect.fail("nothing is refused"))

// inTurn answers each plan of a restore in place with the next of answers, and
// keeps what was asked for.
function inTurn(...answers: StubHandler[]) {
  const asked: unknown[] = []
  const route: StubHandler = (c) => {
    asked.push((c.body as { input: unknown }).input)
    const next = answers.shift()
    if (next === undefined) throw new Error("one plan too many was asked for")
    return typeof next === "function" ? next(c) : next
  }
  return { asked, routes: { [INPLACE]: route } }
}

describe("superuser rights", () => {
  const box = () => screen.queryByRole("checkbox", { name: "Restore with superuser rights" })
  const ticked = () => box()?.getAttribute("aria-checked")
  const objects = () => screen.queryByRole("region", { name: "Objects that need superuser rights" })
  const ofShop = { repo: "dst-01", snapshot: "4f9c2a1b7d55", kind: "database" }
  const newName = () => screen.getByLabelText("New database name")
  const notBusy = () => waitFor(() => expect(screen.getByRole("button", { name: "Review change" }).getAttribute("aria-busy")).toBe("false"))

  async function refuse(user: User) {
    await user.click(mode("Restore in place"))
    await review(user)
    await screen.findByText("This dump needs superuser rights")
  }

  test("are offered once a plan was refused for want of them", async () => {
    const { asked, routes } = inTurn(refusal(restoreRefusals.superuser), planned())
    const { user } = setup(routes)
    await restore(user, SHOP)
    await user.click(mode("Restore in place"))
    expect(box()).toBeNull()
    await review(user)
    const alert = await findRefused()
    expect(alert.textContent).toBe("This dump needs superuser rightsNothing was changed. The database's own users may not load 2 of its objects.")
    expect([...objects()!.querySelectorAll("li")].map((li) => li.textContent)).toEqual(["TABLE public.audit: belongs to postgres", "EXTENSION pg_stat_statements: only the superuser can create it"])
    const note = document.getElementById(box()!.getAttribute("aria-describedby")!)!
    expect(note.textContent).toContain("Every statement of the dump then runs as the superuser of shop-db.")
    expect(note.children).toHaveLength(5)
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Review change" }))
    // From the button, back over Cancel to the box and to the list.
    const back: Element[] = []
    for (let i = 0; i < 3; i++) {
      await user.tab({ shift: true })
      back.push(document.activeElement!)
    }
    expect(back).toEqual([screen.getByRole("button", { name: "Cancel" }), box(), objects()])
    expect(ticked()).toBe("false")
    await user.click(box()!)
    await review(user)
    await screen.findByRole("button", { name: "Restore" })
    expect(asked).toEqual([ofShop, { ...ofShop, superuser: true }])
  }, 20_000)

  test("count the objects that a long list leaves out", async () => {
    const { user } = setup(inTurn(refusal(restoreRefusals.superuserWorst)).routes)
    await restore(user, SHOP)
    await refuse(user)
    expect(refused()!.textContent).toContain("may not load 332 of its objects.")
    expect(within(objects()!).getByText("and 312 more")).toBeTruthy()
  }, 20_000)

  test("refused once more are read out once more", async () => {
    const { user } = setup(inTurn(refusal(restoreRefusals.superuser), refusal(restoreRefusals.superuser)).routes)
    await restore(user, SHOP)
    await refuse(user)
    const before = refused()!
    await review(user)
    await waitFor(() => expect(before.isConnected).toBe(false))
    expect(refused()!.textContent).toBe(before.textContent)
  }, 20_000)

  test("are not offered where no PostgreSQL database is restored", async () => {
    const all = snapshotsRebuilt.concat(snapshotsDefault).map((s, i) => ({ ...s, id: `${i}${s.id}`, unconfirmed: undefined, superuserNeeded: "refused" }))
    const { user, planned } = setup({ [SNAPSHOTS]: ok({ snapshots: all }) })
    for (const { id, kind, source } of all) {
      await restore(user, id.slice(0, 8))
      expect(box(), `a copy of ${source}`).toBeNull()
      await user.click(mode("Restore in place"))
      expect(box() !== null, `${source} in place`).toBe(kind === "db" && source.includes("/"))
      const inPlace = box() === null
      if (inPlace) {
        await review(user)
        await screen.findByRole("button", { name: "Restore" })
        await user.keyboard("{Escape}")
      } else {
        await user.click(box()!)
        await user.click(mode("Restore a copy"))
        await review(user)
        await screen.findByRole("button", { name: "Apply" })
        await user.keyboard("{Escape}")
      }
      await user.click(await screen.findByRole("button", { name: "Cancel" }))
      if (inPlace) await user.click(await screen.findByRole("button", { name: "Discard changes" }))
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    }
    expect(planned).toHaveLength(all.length)
    expect(planned.filter((p) => "superuser" in (p.input as object))).toEqual([])
  }, 60_000)

  test("go with another mode or name", async () => {
    const { asked, routes } = inTurn(refusal(restoreRefusals.superuser), refusal(restoreRefusals.superuser), planned())
    const { user } = setup(routes)
    await restore(user, SHOP)
    await refuse(user)
    await user.click(box()!)
    await user.click(mode("Restore into a new database"))
    await user.type(newName(), "shop_copy")
    expect(box()).toBeNull()
    expect(objects()).toBeNull()
    await user.click(mode("Restore in place"))
    expect(box()).toBeNull()
    await review(user)
    await screen.findByText("This dump needs superuser rights")
    expect(ticked()).toBe("false")
    await user.click(box()!)
    await user.click(mode("Restore a copy"))
    expect(box()).toBeNull()
    await user.click(mode("Restore in place"))
    expect(box()).toBeNull()
    await review(user)
    await screen.findByRole("button", { name: "Restore" })
    expect(asked).toEqual([ofShop, ofShop, ofShop])
  }, 20_000)

  test("that the last restore needed come back unticked with another mode or name", async () => {
    const { user } = setup({ [SNAPSHOTS]: ok({ snapshots: snapshotsRefused }) })
    await restore(user, SHOP)
    await user.click(mode("Restore in place"))
    const again = [() => user.click(mode("Restore into a new database")), () => user.type(newName(), "s"), () => user.clear(newName()), () => user.click(mode("Restore a copy")).then(() => user.click(mode("Restore in place")))]
    for (const change of again) {
      await user.click(box()!)
      expect(ticked()).toBe("true")
      await change()
      expect(ticked()).toBe("false")
    }
  }, 20_000)

  test("are not offered by the answer to a restore that is no longer asked for", async () => {
    let answer: (r: StubResponse) => void = () => {}
    const { asked, routes } = inTurn(() => new Promise<StubResponse>((resolve) => (answer = resolve)), planned())
    const { user } = setup(routes)
    await restore(user, SHOP)
    await user.click(mode("Restore in place"))
    await review(user)
    await waitFor(() => expect(asked).toHaveLength(1))
    await user.click(mode("Restore into a new database"))
    await user.type(newName(), "shop_copy")
    await notBusy()
    await act(async () => answer(refusal(restoreRefusals.superuser)))
    await review(user)
    await screen.findByRole("button", { name: "Restore" })
    await user.keyboard("{Escape}")
    await screen.findByRole("dialog", { name: "Restore a snapshot" })
    expect([box(), refused()]).toEqual([null, null])
    expect(asked).toEqual([ofShop, { ...ofShop, newName: "shop_copy" }])
  }, 20_000)

  test("given up while the plan is made are not in the review", async () => {
    let answer: (r: StubResponse) => void = () => {}
    const { asked, routes } = inTurn(refusal(restoreRefusals.superuser), () => new Promise<StubResponse>((resolve) => (answer = resolve)), planned())
    const { user } = setup(routes)
    await restore(user, SHOP)
    await refuse(user)
    await user.click(box()!)
    await review(user)
    await waitFor(() => expect(asked).toHaveLength(2))
    await user.click(box()!)
    await notBusy()
    expect([ticked(), objects()?.querySelectorAll("li").length]).toEqual(["false", 2])
    await act(async () => answer(planned()))
    expect(screen.queryByRole("button", { name: "Apply" })).toBeNull()
    await review(user)
    await screen.findByRole("button", { name: "Restore" })
    expect(asked).toEqual([ofShop, { ...ofShop, superuser: true }, ofShop])
  }, 20_000)

  test.each([true, false])("stay as they were chosen, ticked %s, whatever is answered", async (on) => {
    let elevated = true
    let answer: (r: StubResponse) => void = () => {}
    const code = () => (elevated ? planned() : problem(403, "auth.step_up_required", "Enter a code"))
    const { asked, routes } = inTurn(refusal(restoreRefusals.superuser), refusal(restoreRefusals.users), code, () => new Promise<StubResponse>((resolve) => (answer = resolve)), planned())
    const { user } = setup(routes)
    await restore(user, SHOP)
    await refuse(user)
    if (on) await user.click(box()!)
    const stands = (what: string) => {
      expect([ticked(), objects()?.querySelectorAll("li").length], what).toEqual([String(on), 2])
    }

    await review(user)
    expect(await screen.findByText(restoreRefusals.users.detail)).toBeTruthy()
    stands("after another refusal")

    elevated = false
    await review(user)
    await user.click(within(await screen.findByRole("dialog", { name: "Enter your authenticator code" })).getByRole("button", { name: "Cancel" }))
    await notBusy()
    stands("after a cancelled code")

    await review(user)
    await waitFor(() => expect(screen.getByRole("button", { name: "Review change" }).getAttribute("aria-busy")).toBe("true"))
    stands("while the plan is made")
    answer(planned())
    await screen.findByRole("button", { name: "Restore" })
    await user.keyboard("{Escape}")
    await screen.findByRole("dialog", { name: "Restore a snapshot" })
    stands("after the review was closed")

    await review(user)
    await screen.findByRole("button", { name: "Restore" })
    const input = on ? { ...ofShop, superuser: true } : ofShop
    expect(asked).toEqual([ofShop, input, input, input, input])
  }, 30_000)

  const other = { ...snapshotsDefault[2]!, id: "0badc0de0001" }
  // A slow destination: the first list comes at once, the next ones do not.
  const slowList = () => {
    let read = false
    return () => {
      if (read) return hang()
      read = true
      return ok({ snapshots: [...snapshotsDefault, other] })
    }
  }

  test.each([true, false])("are offered after a load that failed for want of them, its dialog closed before: %s", async (closed) => {
    const { asked, routes } = inTurn(planned(), planned())
    const { user, finish } = setup({ ...routes, [SNAPSHOTS]: slowList() })
    await restore(user, SHOP)
    await user.click(mode("Restore in place"))
    await review(user)
    await apply(user, "nightly-files")
    await screen.findByRole("dialog", { name: "Restoring in place" })
    if (closed) await user.keyboard("{Escape}")
    await finish({ state: "failed", error: restoreFailures.superuser })
    if (closed) {
      await waitFor(() => expect(toasted()).toContain(restoreFailures.superuser.message))
      expect(document.querySelector(".dr-toast-progress"), "the toast does not go by itself").toBeNull()
    } else {
      expect((await findRefused()).textContent).toBe(`This dump needs superuser rights${restoreFailures.superuser.message}`)
      await user.keyboard("{Escape}")
    }
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())

    await restore(user, "0badc0de")
    expect(toasted(), "the toast does not cover the next restore").toBe("")
    await user.click(mode("Restore in place"))
    expect(box(), "another snapshot").toBeNull()
    await user.click(screen.getByRole("button", { name: "Cancel" }))
    await user.click(await screen.findByRole("button", { name: "Discard changes" }))
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())

    const form = await restore(user, SHOP)
    expect(box(), "a copy").toBeNull()
    await user.click(mode("Restore in place"))
    expect(within(form).getByText("The last restore needed superuser rights").parentElement!.textContent).toContain(restoreFailures.superuser.message)
    expect(refused(), "nothing was refused just now").toBeNull()
    expect(ticked()).toBe("false")
    await user.click(mode("Restore into a new database"))
    await user.type(newName(), "shop_copy")
    expect(ticked()).toBe("false")
    await user.click(box()!)
    await review(user)
    await screen.findByRole("button", { name: "Restore" })
    expect(asked).toEqual([ofShop, { ...ofShop, newName: "shop_copy", superuser: true }])
  }, 30_000)

  test("are offered from the list of snapshots, until the plan names the objects", async () => {
    const { asked, routes } = inTurn(refusal(restoreRefusals.superuser), planned())
    const { user } = setup({ ...routes, [SNAPSHOTS]: ok({ snapshots: snapshotsRefused }) })
    const form = await restore(user, SHOP)
    await user.click(mode("Restore in place"))
    expect(within(form).getByText("The last restore needed superuser rights").parentElement!.textContent).toContain(restoreFailures.superuser.superuserNeeded)
    expect(ticked()).toBe("false")
    await review(user)
    await screen.findByText("This dump needs superuser rights")
    expect(within(form).queryByText("The last restore needed superuser rights")).toBeNull()
    await user.click(box()!)
    await review(user)
    await screen.findByRole("button", { name: "Restore" })
    expect(asked).toEqual([ofShop, { ...ofShop, superuser: true }])
  }, 20_000)
})

describe("a dump that cannot be loaded", () => {
  test.each(["users", "newerRelease"] as const)("is refused in the agent's words: %s", async (why) => {
    const { user } = setup(inTurn(refusal(restoreRefusals[why])).routes)
    await restore(user, SHOP)
    await user.click(mode("Restore in place"))
    await review(user)
    expect((await findRefused()).textContent).toBe(restoreRefusals[why].detail)
    expect(screen.queryByRole("checkbox")).toBeNull()
  })

  test.each([
    ["asItWas", "The restore failed"],
    ["heldUp", "The restore failed"],
    ["cutOff", "The restore failed"],
    ["noRoom", "Not enough space"],
  ] as const)("says how its load ended: %s", async (how, title) => {
    const { user, finish } = setup()
    await restore(user, SHOP)
    await user.click(mode("Restore in place"))
    await review(user)
    await apply(user, "nightly-files")
    await screen.findByRole("dialog", { name: "Restoring in place" })
    await finish({ state: "failed", error: restoreFailures[how] })
    expect((await findRefused()).textContent).toBe(`${title}${restoreFailures[how].message}`)
    await user.keyboard("{Escape}")
    await restore(user, SHOP)
    await user.click(mode("Restore in place"))
    expect(screen.queryByRole("checkbox")).toBeNull()
  }, 20_000)
})

describe("materialized views without rows", () => {
  const views = "public.monthly_sales, reports.stock"

  async function run(user: User) {
    await restore(user, SHOP)
    await user.click(mode("Restore in place"))
    await review(user)
    await apply(user, "nightly-files")
    await screen.findByRole("dialog", { name: "Restoring in place" })
  }

  test("are named by the result", async () => {
    const { user, finish } = setup()
    await run(user)
    await finish({ output: restoreEmptyViewsResult })
    const result = await screen.findByRole("dialog", { name: "Restored in place" })
    expect(within(result).getByText("Pre-restore snapshot 9e7b1c04 holds the database as it was.")).toBeTruthy()
    expect(within(result).getByText(`These materialized views are empty, because their query failed: ${views}.`)).toBeTruthy()
    expect(within(result).getByText("Their owner may lack a right on a table they read.")).toBeTruthy()
  }, 20_000)

  test("are named by the toast when the dialog was closed", async () => {
    const { user, finish } = setup()
    await run(user)
    await user.keyboard("{Escape}")
    await finish({ output: restoreEmptyViewsResult })
    await waitFor(() => expect(toasted()).toContain(`These materialized views are empty, because their query failed: ${views}.`))
    expect(document.querySelector(".dr-toast-progress"), "the toast does not go by itself").toBeNull()
  }, 20_000)
})

describe("a MySQL database that no grant is for", () => {
  const noGrants = "no grant in instance shop-db is for database shop"
  const output = { snapshot: "4f9c2a1b7d55", kind: "database", targets: ["shop-db/shop"], noGrants }

  test.each([
    ["the result", false],
    ["the toast when the dialog was closed", true],
  ])("is told by %s", async (_, closed) => {
    const { user, finish } = setup()
    await restore(user, SHOP)
    await user.click(mode("Restore in place"))
    await review(user)
    await apply(user, "nightly-files")
    await screen.findByRole("dialog", { name: "Restoring in place" })
    if (closed) await user.keyboard("{Escape}")
    await finish({ output })
    if (closed) await waitFor(() => expect(toasted()).toContain(noGrants))
    else expect(within(await screen.findByRole("dialog", { name: "Restored in place" })).getByText(noGrants)).toBeTruthy()
  }, 20_000)
})

// An apply plans once more before it answers, so it takes as long.
describe("while the plan is made", () => {
  const line = () => screen.queryByText("Reading the snapshot. This can take a minute or two.")

  test.each([
    ["the form", INPLACE, () => Promise.resolve(), review],
    [
      "the review that is applied",
      `${HOST}/backups.restore.inplace/v1/apply`,
      async (user: User) => {
        await review(user)
        await user.type(await screen.findByLabelText("Type nightly-files to confirm"), "nightly-files")
      },
      (user: User) => apply(user),
    ],
  ])("%s says what takes so long, and not while a code is asked for", async (_, route, before, ask) => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      let elevated = false
      let answer: (r: StubResponse) => void = () => {}
      setup({
        [route]: () => (elevated ? new Promise<StubResponse>((resolve) => (answer = resolve)) : problem(403, "auth.step_up_required", "Enter a code")),
        "POST /api/v1/auth/step-up": () => {
          elevated = true
          return { body: { elevatedUntil: "2099-01-01T00:00:00Z" } }
        },
      })
      const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
      const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))
      await restore(user, SHOP)
      await user.click(mode("Restore in place"))
      await before(user)
      const region = screen.getAllByRole("status").find((r) => r.textContent === "" && !r.hasAttribute("aria-label"))!
      await ask(user)
      const code = await screen.findByLabelText("Authenticator code")
      await pass(10_000)
      expect(line()).toBeNull()
      await user.type(code, "123456")
      if (!elevated) await user.keyboard("{Enter}")
      await waitFor(() => expect(screen.queryByLabelText("Authenticator code")).toBeNull())
      await pass(2000)
      expect(line()).toBeNull()
      await pass(1500)
      expect(line()).toBe(region)
      expect(region.getAttribute("aria-live")).toBe("polite")
      answer(refusal(restoreRefusals.users))
      expect(await screen.findByText(restoreRefusals.users.detail)).toBeTruthy()
      expect(line()).toBeNull()
      expect(region.isConnected).toBe(true)
    } finally {
      vi.useRealTimers()
    }
  }, 20_000)
})

describe("from the snapshot browser", () => {
  test("a folder is what is restored", async () => {
    const { user, planned } = setup()
    await user.click(await screen.findByRole("link", { name: "Browse snapshot a81d33e0" }))
    await user.click(await screen.findByRole("link", { name: "config/" }))
    await user.click(await screen.findByRole("button", { name: "Restore this folder" }))
    await screen.findByRole("dialog", { name: "Restore a snapshot" })
    expect((screen.getByLabelText("Paths to restore") as HTMLTextAreaElement).value).toBe("/config")
    expect(screen.getAllByRole("radio")).toHaveLength(2)
    await review(user)
    await screen.findByRole("button", { name: "Apply" })
    expect(planned[0]!.input).toEqual({ repo: "dst-01", snapshot: "a81d33e0f2c4", paths: ["/config"] })
  }, 20_000)

  test("a snapshot that lacks files says so", async () => {
    const { user } = setup({ [`${HOST}/backups.snapshot.list/v1/read`]: ok({ snapshots: snapshotsIncomplete }) })
    await user.click(await screen.findByRole("link", { name: "Browse snapshot a81d33e0" }))
    expect(await screen.findByRole("heading", { name: "Snapshot a81d33e0" })).toBeTruthy()
    expect(screen.getByText("Incomplete")).toBeTruthy()
    await user.click(await screen.findByRole("link", { name: "config/" }))
    expect(screen.getByText("Incomplete")).toBeTruthy()
  })

  test("a folder of a volume is restored only as a copy", async () => {
    const { user, planned } = setup()
    await user.click(await screen.findByRole("link", { name: "Browse snapshot c02e9f17" }))
    await user.click(await screen.findByRole("link", { name: "config/" }))
    await user.click(await screen.findByRole("button", { name: "Restore this folder" }))
    const form = await screen.findByRole("dialog", { name: "Restore a snapshot" })
    expect(within(form).queryByRole("radio")).toBeNull()
    expect(within(form).getByText("Part of a volume is restored as a copy. Only a whole volume goes back in place.")).toBeTruthy()
    await review(user)
    await screen.findByRole("button", { name: "Apply" })
    expect(planned).toEqual([{ action: "backups.restore.copy", input: { repo: "dst-01", snapshot: "c02e9f17b8a1", paths: ["/var/lib/docker/volumes/shop_uploads/config"] } }])
  }, 20_000)

  test("a page opened by its address offers a copy, since it does not know the snapshot's kind", async () => {
    const { user } = setup({}, "/hosts/h1/backups/snapshots/dst-01/a81d33e0f2c4")
    await user.click(await screen.findByRole("button", { name: "Restore this snapshot" }))
    const form = await screen.findByRole("dialog", { name: "Restore a snapshot" })
    expect(within(form).getByText("a81d33e0")).toBeTruthy()
    expect(screen.queryByRole("radio")).toBeNull()
  })

  test("only an admin restores", async () => {
    setup({}, "/hosts/h1/backups/snapshots/dst-01/a81d33e0f2c4", "operate")
    await screen.findByRole("table", { name: "Folder entries" })
    expect(screen.queryByRole("button", { name: /^Restore/ })).toBeNull()
  })
})

describe("restored copies", () => {
  test("are listed, and deleting one asks its id", async () => {
    const { user, planned, applied } = setup()
    const table = await screen.findByRole("table", { name: "Restored copies" })
    expect(within(table).getByText(restoreCopyResult.path)).toBeTruthy()
    expect(within(table).getByText("1 path")).toBeTruthy()
    expect(within(table).getByText("Whole snapshot")).toBeTruthy()
    await user.click(within(table).getByRole("button", { name: `Delete the restored copy ${restoreCopyResult.id}` }))
    await apply(user, restoreCopyResult.id)
    expect(planned).toEqual([{ action: "backups.restore.delete", input: { id: restoreCopyResult.id } }])
    expect(applied[0]).toMatchObject({ confirmation: restoreCopyResult.id })
  }, 20_000)

  test("show how to make one when there is none, and an operator cannot delete", async () => {
    setup({ [`${HOST}/backups.restore.list/v1/read`]: ok({ restores: [] }) })
    expect(await screen.findByText("No restored copies. Restore on a snapshot makes one.")).toBeTruthy()
  })

  test("are only read by an operator", async () => {
    setup({}, "/hosts/h1/backups", "operate")
    await screen.findByRole("table", { name: "Restored copies" })
    expect(screen.queryByRole("button", { name: /^(Delete|Restore)/ })).toBeNull()
  })
})
