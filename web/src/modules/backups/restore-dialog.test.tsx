import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { Route, Routes } from "react-router"
import { afterEach, describe, expect, test, vi } from "vitest"
import { changeQueryKey } from "@/api/client"
import type { Change } from "@/api/types"
import { StepUpProvider } from "@/components/step-up-dialog"
import { plansDefault, reposDefault, restoreCopyResult, restoreInplaceResult, restoreNewDatabaseResult, restoreNoSpace, restoresDefault, snapshotLs, snapshotsDefault, snapshotsIncomplete, snapshotsRebuilt, snapshotsShared } from "@/modules/m12-fixtures"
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
      planned.push({ action, input: (c.body as { input: unknown }).input })
      return { body: makePlan(action, { hostId: "h1", confirmation: action === "backups.restore.inplace" ? "nightly-files" : action === "backups.restore.delete" ? restoreCopyResult.id : null }) }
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
    <StepUpProvider>
      <Routes>
        <Route path="/hosts/:hostId/backups/*" element={<BackupsRoutes hostId="h1" />} />
      </Routes>
      <Toaster />
    </StepUpProvider>,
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
  const button = await screen.findByRole("button", { name: "Apply" })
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
    expect(screen.getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(true)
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
    await screen.findByRole("button", { name: "Apply" })
    expect(planned[0]!.input).toEqual({ repo: "dst-01", snapshot: "c02e9f17b8a1", kind: "volume" })
  })

  test("a folder of a volume is told that the whole volume is replaced", async () => {
    const volume = snapshotsDefault.find((s) => s.kind === "volume")!
    const { user } = setup()
    const form = await restore(user, volume.id.slice(0, 8))
    await user.type(within(form).getByLabelText("Paths to restore"), "/2026/12")
    await user.click(mode("Restore in place"))
    expect(within(form).getByText("The whole volume, not only /2026/12: a folder is restored alone only as a copy.")).toBeTruthy()
  })

  test("a database goes over itself, or into a new one when it is named", async () => {
    const { user, planned, finish } = setup()
    const form = await restore(user, "4f9c2a1b")
    await user.click(mode("Restore in place"))
    const warning = within(form).getByText("Database shop on shop-db is overwritten").parentElement!
    expect(warning.textContent).toContain("Tables and other objects that are not in the dump stay.")
    await user.type(screen.getByLabelText("New database name (optional)"), "Shop")
    expect(within(form).getByText("Use lower case letters, digits and underscores, at most 63")).toBeTruthy()
    await user.clear(screen.getByLabelText("New database name (optional)"))
    await user.type(screen.getByLabelText("New database name (optional)"), "shop_restored")
    expect(within(form).queryByText("Database shop on shop-db is overwritten")).toBeNull()
    expect(within(form).getByText("Restoring into a new database asks for your authenticator code first.")).toBeTruthy()
    await review(user)
    await apply(user, "nightly-files")
    expect(planned[0]!.input).toEqual({ repo: "dst-01", snapshot: "4f9c2a1b7d55", kind: "database", newName: "shop_restored" })
    await screen.findByRole("dialog", { name: "Restoring into a new database" })
    await finish({ output: restoreNewDatabaseResult })
    const result = await screen.findByRole("dialog", { name: "Restored into a new database" })
    expect(within(result).getByText("shop-db/shop_restored")).toBeTruthy()
  }, 20_000)
})

test("a snapshot of another host is told as such", async () => {
  const { user } = setup({ [`${HOST}/backups.snapshot.list/v1/read`]: ok({ snapshots: snapshotsShared }) })
  let form = await restore(user, "a81d33e0")
  expect(within(form).queryByText("Host")).toBeNull()
  await user.keyboard("{Escape}")
  form = await restore(user, "e3b0c442")
  expect(within(form).getByText("Host").nextElementSibling?.textContent).toBe("Another one, or this one before it was enrolled anew")
})

test("a snapshot that lacks files says so, and what a volume loses by it", async () => {
  const { user } = setup({ [`${HOST}/backups.snapshot.list/v1/read`]: ok({ snapshots: snapshotsIncomplete }) })
  let form = await restore(user, "5c0d7e21")
  expect(within(form).queryByText("Incomplete snapshot")).toBeNull()
  await user.keyboard("{Escape}")
  form = await restore(user, "c02e9f17")
  const warning = within(form).getByText("Incomplete snapshot").parentElement!
  expect(warning.textContent).toContain("It lacks files that restic could not read, or a container used the volume meanwhile. An older one may be whole.")
  await user.click(mode("Restore in place"))
  expect(within(form).getByText("Files the snapshot does not hold are deleted, also those restic could not read.")).toBeTruthy()
})

describe("an unconfirmed dump", () => {
  const rebuilt = { [`${HOST}/backups.snapshot.list/v1/read`]: ok({ snapshots: snapshotsRebuilt }) }

  test("of a database goes into a new database only, and a refused name shows at its field", async () => {
    const { user } = setup({ ...rebuilt, [`${HOST}/backups.restore.inplace/v1/plan`]: problem(400, "request.invalid_input", "instance shop-db already has a database shop", "/newName") })
    const form = await restore(user, "4f9c2a1b")
    expect(within(form).getByText("Not confirmed complete")).toBeTruthy()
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
    expect(within(form).getByText("A folder of a volume is restored as a copy. Only the whole volume can be restored in place.")).toBeTruthy()
    await review(user)
    await screen.findByRole("button", { name: "Apply" })
    expect(planned).toEqual([{ action: "backups.restore.copy", input: { repo: "dst-01", snapshot: "c02e9f17b8a1", paths: ["/config"] } }])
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
