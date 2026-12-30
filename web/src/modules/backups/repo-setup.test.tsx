import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { afterEach, describe, expect, test, vi } from "vitest"
import { changeQueryKey } from "@/api/client"
import type { Change } from "@/api/types"
import { StepUpProvider } from "@/components/step-up-dialog"
import { destinationsDefault, destinationsRestored, locationRefusal, plansDefault, recoveryKit, recoveryKitUnchanged, reposDefault, snapshotsDefault } from "@/modules/m12-fixtures"
import { makeChange, makeHost, makePlan, renderWithProviders, stubFetch, type FetchCall, type StubHandler, type StubResponse } from "@/test/utils"
import { BackupsPage } from "./backups-page"

const HOST = "POST /api/v1/hosts/h1/actions"
const ACTIONS = "POST /api/v1/actions"
const REVEAL = `${HOST}/backups.repo.reveal/v1/reveal`
const LOCATION = "s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel/web-1"
const PASTED = "pasted-secret-0123456789"
const ok = (output: unknown): StubResponse => ({ body: { output } })
const problem = (status: number, code: string, detail: string): StubResponse => ({ status, body: { type: "about:blank", title: detail, status, detail, code } })

const ADOPT = `${ACTIONS}/backups.repo.adopt/v1/plan`
const OLDER = "s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel/old-name"
const WHERE = `Only if the recovery kit names another one than ${LOCATION}, as when the host was renamed since.`
const invalid = (path: string, message: string): StubResponse => ({
  status: 422,
  body: { type: "about:blank", title: "Invalid input", status: 422, code: "request.invalid_input", detail: "the repository input is invalid", errors: [{ path, message }] },
})
// What a host says of the repository that it could not open.
const SAID: Partial<Record<string, string>> = {
  "backups.wrong_password": "the password does not open the repository named web-1 at the destination",
  not_found: "there is no repository named web-1 at the destination",
  "backups.restic_failed": "restic could not open the destination: ssh: Permission denied (publickey).",
}
const described = (field: HTMLElement) => document.getElementById(field.getAttribute("aria-describedby")!)?.textContent

// Ends says how each change the page applies ends: "done", "running",
// "released", or the error code its host step or, for adopt, the change itself
// fails with.
type Ends = "done" | "running" | "released" | (string & {})

interface Rig {
  calls: FetchCall[]
  client: ReturnType<typeof renderWithProviders>["client"]
  planned: { action: string; input: unknown }[]
  // finish ends the change id that was left running.
  finish: (id: string, how: Ends) => Promise<void>
}

// The destinations when web-1 has no repository.
const unused = destinationsDefault.map((d) => ({ ...d, hosts: d.hosts.filter((h) => h !== "web-1"), outOfDate: [] }))

// setup renders the tab of a host without a repository; ends are the changes'
// ends in the order the page applies them.
function setup(ends: Ends[], routes: Record<string, StubHandler> = {}, repos: unknown[] = []): Rig {
  const changes = new Map<string, { change: Change; how: Ends }>()
  const planned: Rig["planned"] = []
  const answers: Record<string, StubHandler> = {}
  const handled = (id: string): Change => {
    const { change, how } = changes.get(id)!
    if (how === "done") return { ...change, state: "completed" }
    if (how === "running") return change
    if (how === "released") return { ...change, state: "abandoned" }
    const composite = change.class === "composite"
    return { ...change, state: "failed", error: { code: composite ? "core.child_failed" : how, message: composite ? `step attach: ${how}` : (SAID[how] ?? `refused: ${how}`) } }
  }
  for (const action of ["backups.repo.init", "backups.repo.adopt"]) {
    answers[`${ACTIONS}/${action}/v1/plan`] = (c) => {
      planned.push({ action, input: (c.body as { input: unknown }).input })
      return { body: makePlan(action) }
    }
    answers[`${ACTIONS}/${action}/v1/apply`] = () => {
      const id = `c${changes.size + 1}`
      const change = makeChange(action, null, { id, class: action === "backups.repo.init" ? "composite" : "compensable", state: "applying" })
      changes.set(id, { change, how: ends[changes.size] ?? "done" })
      return { status: 202, body: change }
    }
  }
  for (const id of ["c1", "c2", "c3", "c4"]) {
    answers[`GET /api/v1/changes/${id}`] = () => ({ body: handled(id) })
    answers[`GET /api/v1/changes/${id}/steps`] = () => {
      const { how } = changes.get(id)!
      const failed = how !== "done" && how !== "running"
      return { body: { steps: [{ id: "attach", ordinal: 2, host: "h1", action: "backups.repo.attach/v1", state: "applying", attempt: 1, childChangeId: `${id}-child`, earlierChildChangeIds: null, childDeadline: null, error: failed ? { code: "core.child_failed", message: how } : null }] } }
    }
    answers[`GET /api/v1/changes/${id}-child`] = () => ({ body: makeChange("backups.repo.attach", null, { id: `${id}-child`, state: "failed", error: { code: changes.get(id)!.how, message: SAID[changes.get(id)!.how] ?? `refused: ${changes.get(id)!.how}` } }) })
    answers[`POST /api/v1/changes/${id}/output`] = { body: { value: recoveryKit } }
  }
  const calls = stubFetch({
    [`${ACTIONS}/core.host.list/v1/read`]: ok({ hosts: [makeHost()] }),
    [`${ACTIONS}/backups.destination.list/v1/read`]: ok({ destinations: repos.length === 0 ? unused : destinationsDefault }),
    [`${ACTIONS}/backups.destination.names/v1/read`]: ok({ destinations: destinationsDefault.map(({ id, name, kind, credentialsVersion }) => ({ id, name, kind, credentialsVersion })) }),
    [`${HOST}/backups.repo.list/v1/read`]: ok({ repos }),
    [`${HOST}/backups.plan.list/v1/read`]: ok({ plans: repos.length === 0 ? [] : plansDefault }),
    [`${HOST}/backups.snapshot.list/v1/read`]: ok({ snapshots: snapshotsDefault }),
    [`${HOST}/backups.restore.list/v1/read`]: ok({ restores: [] }),
    ...answers,
    ...routes,
  })
  const { client } = renderWithProviders(
    <StepUpProvider>
      <BackupsPage hostId="h1" />
      <Toaster />
    </StepUpProvider>,
  )
  const finish = async (id: string, how: Ends) => {
    changes.get(id)!.how = how
    await client.invalidateQueries({ queryKey: changeQueryKey(id) })
  }
  return { calls, client, planned, finish }
}

const taken = (calls: FetchCall[]) => calls.filter((c) => c.path.endsWith("/output")).length

async function openSetup(user: ReturnType<typeof userEvent.setup>) {
  // The host's name ends the location, so wait until it is read.
  await waitFor(() => expect(vi.mocked(fetch).mock.calls.some(([u]) => String(u).includes("core.host.list"))).toBe(true))
  await user.click(await screen.findByRole("button", { name: "Set up a repository" }))
  return screen.findByRole("dialog", { name: "Set up a repository on web-1" })
}

async function review(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole("button", { name: "Review change" }))
  await apply(user)
}

async function apply(user: ReturnType<typeof userEvent.setup>) {
  const button = await screen.findByRole("button", { name: "Apply" })
  await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false))
  await user.click(button)
}

const kitDialog = () => screen.findByRole("dialog", { name: "Recovery kit of web-1" })

afterEach(() => {
  toast.dismiss()
  vi.unstubAllGlobals()
})

describe("a new repository", () => {
  test("shows where it goes, ends in the kit once and drops it on Done", async () => {
    const { calls, planned } = setup(["done"])
    const user = userEvent.setup()
    const dialog = await openSetup(user)
    expect(await within(dialog).findByText(LOCATION)).toBeTruthy()
    expect(within(dialog).getByText("Darkpanel makes its password and shows it once, in the recovery kit.")).toBeTruthy()
    const listed = calls.filter((c) => c.path.includes("backups.repo.list")).length
    await review(user)
    const kit = await kitDialog()
    expect(planned).toEqual([{ action: "backups.repo.init", input: { hostId: "h1", destination: "dst-01" } }])
    expect((within(kit).getByLabelText("Password") as HTMLInputElement).value).toBe(recoveryKit.password)
    expect(within(kit).getByText("Store this outside Darkpanel; without it the backups cannot be read.")).toBeTruthy()
    expect(within(kit).getByRole("button", { name: "Copy password" })).toBeTruthy()
    expect(within(kit).getByRole("button", { name: "Download" })).toBeTruthy()
    expect(within(kit).queryByRole("button", { name: "Reveal" })).toBeNull()
    await waitFor(() => expect(calls.filter((c) => c.path.includes("backups.repo.list")).length).toBeGreaterThan(listed))
    await user.click(within(kit).getByRole("button", { name: "Done" }))
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(document.body.innerHTML).not.toContain(recoveryKit.password)
    expect(taken(calls)).toBe(1)
  })

  test("an SFTP server that refuses the key is told with the key to add and the way to the destination", async () => {
    const destination = destinationsDefault.find((d) => d.kind === "sftp")!
    setup(["backups.restic_failed"], { [`${ACTIONS}/backups.destination.list/v1/read`]: ok({ destinations: [destination] }) })
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    const alert = within(await screen.findByRole("alert"))
    expect(alert.getByRole("heading", { name: `The server refused the key of ${destination.name}` })).toBeTruthy()
    expect(alert.getByText(`Add this key to authorized_keys of ${destination.sftp!.user} on ${destination.sftp!.host}, then try again.`)).toBeTruthy()
    expect((alert.getByLabelText("Public key") as HTMLInputElement).value).toBe(destination.sftp!.publicKey)
    expect(alert.getByRole("link", { name: "Open the backup destinations" }).getAttribute("href")).toBe("/settings/backup-destinations")
  })

  test("a server that takes no keys at all is not said to refuse one", async () => {
    const said = "restic could not open the destination: ssh: Permission denied (password)."
    const child = makeChange("backups.repo.attach", null, { id: "c1-child", state: "failed", error: { code: "backups.restic_failed", message: said } })
    setup(["backups.restic_failed"], { "GET /api/v1/changes/c1-child": () => ({ body: child }) })
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    expect((await screen.findByRole("alert")).textContent).toContain(said)
    expect(screen.queryByText(/The server refused the key/)).toBeNull()
  })

  test("a repository the host had before keeps its place, which the page cannot always know of", async () => {
    setup([])
    const dialog = await openSetup(userEvent.setup())
    expect(await within(dialog).findByText("If Darkpanel holds the password of an earlier one, its place and password are used.")).toBeTruthy()
  })

  test("one whose password Darkpanel holds is not called new, nor given a place it may not have", async () => {
    // The controller goes by the name the host had when the repository was made.
    const [s3] = destinationsDefault
    setup([], { [`${ACTIONS}/backups.destination.list/v1/read`]: ok({ destinations: [{ ...s3, hosts: ["web-1"], cannotForget: ["web-1"] }] }) })
    const dialog = await openSetup(userEvent.setup())
    expect(await within(dialog).findByText("Darkpanel holds the password of the repository this host had here.")).toBeTruthy()
    expect(within(dialog).getByText("The setup uses its place and password.")).toBeTruthy()
    expect(within(dialog).queryByText(LOCATION)).toBeNull()
    expect(within(dialog).queryByText(/Darkpanel makes its password/)).toBeNull()
    expect(within(dialog).queryByRole("button", { name: /with its recovery kit/ })).toBeNull()
  })

  test("one it just gave up, whose password Darkpanel does not hold, makes place for a new one", async () => {
    // The controller notices a forget up to a minute later.
    const [s3] = destinationsDefault
    setup([], { [`${ACTIONS}/backups.destination.list/v1/read`]: ok({ destinations: [{ ...s3, hosts: ["web-1"], credentialsWithheld: ["web-1"], withoutPassword: ["web-1"] }] }) })
    const dialog = await openSetup(userEvent.setup())
    expect(await within(dialog).findByText("A new repository is created at")).toBeTruthy()
    expect(within(dialog).getByText(LOCATION)).toBeTruthy()
  })

  test("goes to the destination picked", async () => {
    const { planned } = setup(["done"])
    const user = userEvent.setup()
    const dialog = await openSetup(user)
    await user.click(await within(dialog).findByRole("combobox", { name: "Destination" }))
    await user.click(await screen.findByRole("option", { name: "Storage box (SFTP)" }))
    expect(within(dialog).getByText("sftp:u12345@u12345.your-storagebox.de:/backups/web-1 (port 23)")).toBeTruthy()
    await review(user)
    await kitDialog()
    expect(planned[0]!.input).toEqual({ hostId: "h1", destination: "dst-03" })
  })

  test("closing the dialog early still opens the kit when the change ends", async () => {
    const { calls, finish } = setup(["running"])
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    await screen.findByRole("link", { name: "View change" })
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(document.querySelector(".dr-toast-title")?.textContent).toBe("Still setting up the repository")
    expect(taken(calls)).toBe(0)
    await finish("c1", "done")
    expect((within(await kitDialog()).getByLabelText("Password") as HTMLInputElement).value).toBe(recoveryKit.password)
    expect(taken(calls)).toBe(1)
  })

  test.each([["open", false], ["closed", true]])("one that was given up with Release has no kit, with its dialog %s", async (_, closed) => {
    const { calls, finish } = setup(["running", "done"])
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    await screen.findByRole("link", { name: "View change" })
    if (closed) await user.keyboard("{Escape}")
    await finish("c1", "released")
    await waitFor(() => expect([...document.querySelectorAll(".dr-toast-title")].map((t) => t.textContent)).toContain("The setup was given up"))
    expect(screen.getByText("There is no recovery kit. Set the repository up again once the host answers.")).toBeTruthy()
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(taken(calls)).toBe(0)
    await openSetup(user)
    await review(user)
    expect((within(await kitDialog()).getByLabelText("Password") as HTMLInputElement).value).toBe(recoveryKit.password)
  }, 20_000)

  test("a failure after the dialog was closed is told", async () => {
    const { finish } = setup(["running"])
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    await screen.findByRole("link", { name: "View change" })
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    await finish("c1", "backups.unreachable")
    await waitFor(() => expect([...document.querySelectorAll(".dr-toast-title")].map((t) => t.textContent)).toContain("Couldn't set up the repository"))
    expect(screen.getByRole("button", { name: "Set up a repository" })).toBeTruthy()
  })

  test("another failure stays on screen, and closing it goes back to the destination", async () => {
    setup(["backups.unreachable"])
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    expect(await screen.findByText("refused: backups.unreachable")).toBeTruthy()
    await user.keyboard("{Escape}")
    expect(await screen.findByRole("combobox", { name: "Destination" })).toBeTruthy()
  })

  test("without a free destination the dialog says what to do", async () => {
    setup([], { [`${ACTIONS}/backups.destination.list/v1/read`]: ok({ destinations: [] }) })
    const dialog = await openSetup(userEvent.setup())
    expect(await within(dialog).findByText(/There is no backup destination yet/)).toBeTruthy()
    expect(within(dialog).getByRole("link", { name: "Add a destination" }).getAttribute("href")).toBe("/settings/backup-destinations")
    expect(within(dialog).queryByRole("button", { name: "Review change" })).toBeNull()
  })

  test("a destination that already holds this host's repository is not offered", async () => {
    setup([], {}, reposDefault)
    const user = userEvent.setup()
    const dialog = await openSetup(user)
    await user.click(await within(dialog).findByRole("combobox", { name: "Destination" }))
    expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual(["Backblaze archive (B2)", "Storage box (SFTP)"])
  })
})

describe("a kit that is not there", () => {
  test("one taken before is offered through Reveal, which can be cancelled", async () => {
    let elevated = false
    setup(["done"], {
      "POST /api/v1/changes/c1/output": problem(404, "change.not_found", "no change c1"),
      [REVEAL]: () => (elevated ? { body: { value: recoveryKit } } : problem(403, "auth.step_up_required", "enter an authenticator code to continue")),
      "POST /api/v1/auth/step-up": () => {
        elevated = true
        return { status: 204 }
      },
    })
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    const kit = await kitDialog()
    expect(within(kit).getByText("This kit was already shown. Reveal shows it again.")).toBeTruthy()
    expect(within(kit).queryByLabelText("Password")).toBeNull()
    await user.click(within(kit).getByRole("button", { name: "Reveal" }))
    await user.click(await screen.findByRole("button", { name: "Cancel" }))
    await waitFor(() => expect(screen.queryByLabelText("Authenticator code")).toBeNull())
    expect(screen.queryByRole("alert")).toBeNull()
    await user.click(await screen.findByRole("button", { name: "Reveal" }))
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await user.click(screen.getByRole("button", { name: "Verify" }))
    const password = (await screen.findByLabelText("Password")) as HTMLInputElement
    expect(password.value).toBe(recoveryKit.password)
    await waitFor(() => expect(document.activeElement).toBe(password))
  })

  test("one that could not be read says why, and so does a refused Reveal", async () => {
    setup(["done"], {
      "POST /api/v1/changes/c1/output": problem(503, "unavailable", "the controller is busy"),
      [REVEAL]: problem(503, "unavailable", "the host did not answer in time"),
    })
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    const kit = await kitDialog()
    expect(within(kit).getByText("Couldn't read the kit: the controller is busy. Reveal shows it.")).toBeTruthy()
    await user.click(within(kit).getByRole("button", { name: "Reveal" }))
    expect(await within(kit).findByText("Couldn't reveal the recovery kit: the host did not answer in time")).toBeTruthy()
  })
})

describe("a repository that is already there", () => {
  test("opens with the password the controller holds, which the kit leaves out", async () => {
    const { planned } = setup(["backups.repo_exists", "done"], {
      "POST /api/v1/changes/c2/output": { body: { value: recoveryKitUnchanged } },
      [REVEAL]: { body: { value: recoveryKit } },
    })
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    expect(await screen.findByText("A repository already exists there")).toBeTruthy()
    expect(screen.getByText("It is at Offsite S3, under this host's name or the one it had when the repository was made.")).toBeTruthy()
    expect(screen.queryByText(LOCATION)).toBeNull()
    await user.click(screen.getByRole("button", { name: "Use the existing repository" }))
    await apply(user)
    const kit = await kitDialog()
    expect(planned.map((p) => p.input)).toEqual([
      { hostId: "h1", destination: "dst-01" },
      { hostId: "h1", destination: "dst-01", existing: true },
    ])
    expect(within(kit).getByText("The password is unchanged; Reveal shows it (step-up).")).toBeTruthy()
    expect(within(kit).queryByLabelText("Password")).toBeNull()
    await user.click(within(kit).getByRole("button", { name: "Reveal" }))
    expect(((await within(kit).findByLabelText("Password")) as HTMLInputElement).value).toBe(recoveryKit.password)
  })

  test("asks for the password the controller does not hold, says when it is wrong, then uses it", async () => {
    const { planned } = setup(["backups.repo_exists", "backups.wrong_password", "backups.wrong_password", "done"], {
      "GET /api/v1/changes/c5": { body: makeChange("backups.repo.init", null, { id: "c5", class: "composite" }) },
      "GET /api/v1/changes/c5/steps": { body: { steps: [] } },
      "POST /api/v1/changes/c5/output": { body: { value: recoveryKitUnchanged } },
    })
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    await user.click(await screen.findByRole("button", { name: "Use the existing repository" }))
    await apply(user)

    const field = async () => (await screen.findByLabelText("Repository password")) as HTMLInputElement
    expect((await field()).type).toBe("password")
    expect(screen.getByText("Darkpanel holds no password that opens it. Paste the one from the recovery kit.")).toBeTruthy()
    const use = () => user.click(screen.getByRole("button", { name: "Use the existing repository" }))
    await use()
    expect(await screen.findByText("Paste the password from the recovery kit")).toBeTruthy()
    expect(document.activeElement).toBe(await field())
    await user.type(await field(), "wrong")
    await use()
    await apply(user)
    expect(await screen.findByText("The password does not open the repository named web-1 at the destination. If the recovery kit names another location, enter that too.")).toBeTruthy()
    expect((await field()).value).toBe("")
    await user.type(await field(), PASTED)
    await use()
    await apply(user)
    await screen.findByRole("dialog", { name: "Use the existing repository" })
    await apply(user)
    await kitDialog()
    expect(planned.slice(2)).toEqual([
      { action: "backups.repo.adopt", input: { hostId: "h1", destination: "dst-01", password: "wrong" } },
      { action: "backups.repo.adopt", input: { hostId: "h1", destination: "dst-01", password: PASTED } },
      { action: "backups.repo.init", input: { hostId: "h1", destination: "dst-01", existing: true } },
    ])
    expect(document.body.innerHTML).not.toContain(PASTED)
  })

  test("a check of the password that was given up leads no further", async () => {
    const { planned, finish } = setup(["backups.repo_exists", "backups.wrong_password", "running"])
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    await user.click(await screen.findByRole("button", { name: "Use the existing repository" }))
    await apply(user)
    await user.type(await screen.findByLabelText("Repository password"), PASTED)
    await user.click(screen.getByRole("button", { name: "Use the existing repository" }))
    await apply(user)
    await screen.findByRole("link", { name: "View change" })
    await finish("c3", "released")
    await waitFor(() => expect([...document.querySelectorAll(".dr-toast-title")].map((t) => t.textContent)).toContain("The setup was given up"))
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(planned.map((p) => p.action)).toEqual(["backups.repo.init", "backups.repo.init", "backups.repo.adopt"])
  }, 20_000)

  test("does not keep a pasted password that Darkpanel has taken", async () => {
    setup(["backups.repo_exists", "backups.wrong_password", "done", "backups.wrong_password"])
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    await user.click(await screen.findByRole("button", { name: "Use the existing repository" }))
    await apply(user)
    await user.type(await screen.findByLabelText("Repository password"), PASTED)
    await user.click(screen.getByRole("button", { name: "Use the existing repository" }))
    await apply(user)
    await waitFor(() => expect(screen.queryByText("Check the repository password")).toBeNull())
    await apply(user)
    expect(((await screen.findByLabelText("Repository password")) as HTMLInputElement).value).toBe("")
  })

  test("asks for the password when the plan is refused since the controller keeps none", async () => {
    const inits: unknown[] = []
    const { planned } = setup(["backups.repo_exists", "done", "done"], {
      [`${ACTIONS}/backups.repo.init/v1/plan`]: (c) => {
        inits.push((c.body as { input: unknown }).input)
        return inits.length === 2 ? problem(409, "backups.wrong_password", "the controller keeps no password") : { body: makePlan("backups.repo.init") }
      },
    })
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    await user.click(await screen.findByRole("button", { name: "Use the existing repository" }))
    expect(await screen.findByText("Darkpanel has no password for this repository")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "Enter the password" }))
    await user.type(await screen.findByLabelText("Repository password"), PASTED)
    await user.click(screen.getByRole("button", { name: "Use the existing repository" }))
    await apply(user)
    await screen.findByRole("dialog", { name: "Use the existing repository" })
    await apply(user)
    await kitDialog()
    expect(planned).toEqual([{ action: "backups.repo.adopt", input: { hostId: "h1", destination: "dst-01", password: PASTED } }])
    expect(inits.slice(1)).toEqual(Array(2).fill({ hostId: "h1", destination: "dst-01", existing: true }))
  })

  test("takes the kit of one under another name before a new one is made in its place", async () => {
    const { planned } = setup(["done", "done"], { "POST /api/v1/changes/c2/output": { body: { value: recoveryKitUnchanged } } })
    const user = userEvent.setup()
    const dialog = await openSetup(user)
    await user.click(await within(dialog).findByRole("button", { name: "Use an existing repository with its recovery kit" }))
    const form = await screen.findByRole("dialog", { name: "Use the existing repository" })
    expect(described(within(form).getByLabelText("Location (optional)"))).toBe(WHERE)
    await user.type(within(form).getByLabelText("Repository password"), PASTED)
    await user.type(within(form).getByLabelText("Location (optional)"), OLDER)
    await user.click(within(form).getByRole("button", { name: "Use the existing repository" }))
    await apply(user)
    await screen.findByRole("dialog", { name: "Use the existing repository" })
    await apply(user)
    await kitDialog()
    expect(planned).toEqual([
      { action: "backups.repo.adopt", input: { hostId: "h1", destination: "dst-01", password: PASTED, location: OLDER } },
      { action: "backups.repo.init", input: { hostId: "h1", destination: "dst-01", existing: true } },
    ])
  })

  test("asks for the location when the repository is under another name, and says when that is wrong", async () => {
    const { planned } = setup(["backups.repo_exists", "not_found", "not_found", "done"], {
      "GET /api/v1/changes/c5": { body: makeChange("backups.repo.init", null, { id: "c5", class: "composite" }) },
      "GET /api/v1/changes/c5/steps": { body: { steps: [] } },
      "POST /api/v1/changes/c5/output": { body: { value: recoveryKitUnchanged } },
    })
    const user = userEvent.setup()
    await openSetup(user)
    await review(user)
    await user.click(await screen.findByRole("button", { name: "Use the existing repository" }))
    await apply(user)

    const place = async () => (await screen.findByLabelText("Location (optional)")) as HTMLInputElement
    const use = () => user.click(screen.getByRole("button", { name: "Use the existing repository" }))
    await waitFor(async () => expect(described(await place())).toBe("There is no repository named web-1 at the destination. Enter the location from the recovery kit."))
    expect((await place()).getAttribute("aria-invalid")).toBe("true")
    await waitFor(async () => expect(document.activeElement).toBe(await place()))
    await user.type(await place(), `${OLDER}r`)
    expect(described(await place())).toBe(WHERE)
    await user.type(screen.getByLabelText("Repository password"), PASTED)
    await use()
    await apply(user)
    await waitFor(async () => expect(described(await place())).toBe("There is no repository named web-1 at the destination. Compare the location with the recovery kit."))
    expect((await place()).value).toBe(`${OLDER}r`)
    // Only the location was wrong, as far as anybody knows.
    expect((screen.getByLabelText("Repository password") as HTMLInputElement).value).toBe(PASTED)
    await user.clear(await place())
    await user.type(await place(), ` ${OLDER} `)
    await use()
    await apply(user)
    await screen.findByRole("dialog", { name: "Use the existing repository" })
    await apply(user)
    await kitDialog()
    expect(planned.slice(2)).toEqual([
      { action: "backups.repo.adopt", input: { hostId: "h1", destination: "dst-01", password: PASTED, location: `${OLDER}r` } },
      { action: "backups.repo.adopt", input: { hostId: "h1", destination: "dst-01", password: PASTED, location: OLDER } },
      { action: "backups.repo.init", input: { hostId: "h1", destination: "dst-01", existing: true } },
    ])
    expect(document.body.innerHTML).not.toContain(PASTED)
  })
})

describe("a repository that is set up again", () => {
  const LIST = `${ACTIONS}/backups.destination.list/v1/read`
  const AGAIN = "Set up the repository on web-1 again"

  // rig shows the tab of web-1, whose repository no admin set up as far as the
  // controller knows, until the password was taken.
  function rig(ends: Ends[], routes: Record<string, StubHandler> = {}) {
    let settled = false
    const made = setup(ends, { [LIST]: () => ok({ destinations: settled ? destinationsDefault : destinationsRestored }), ...routes }, reposDefault)
    return Object.assign(made, { settle: () => (settled = true) })
  }

  async function paste(user: ReturnType<typeof userEvent.setup>, password: string) {
    const dialog = await screen.findByRole("dialog", { name: AGAIN })
    await user.type(within(dialog).getByLabelText("Repository password"), password)
    await user.click(within(dialog).getByRole("button", { name: "Set up again" }))
  }

  const open = async (user: ReturnType<typeof userEvent.setup>) => user.click(await screen.findByRole("button", { name: "Set up again: Offsite S3" }))
  const toasts = () => [...document.querySelectorAll(".dr-toast-title")].map((t) => t.textContent)

  test("takes the kit's password alone, and the card has nothing left to say", async () => {
    const { planned, settle, calls } = rig(["done"])
    const user = userEvent.setup()
    await open(user)
    expect(screen.getByText("Password not held by Darkpanel")).toBeTruthy()
    expect(screen.getByText("No new credentials")).toBeTruthy()
    const dialog = await screen.findByRole("dialog", { name: AGAIN })
    expect(within(dialog).getByText("Darkpanel then holds its password and sends this host new credentials. The plans stay.")).toBeTruthy()
    expect(within(dialog).getByText("Do this only for a host you trust: with the credentials it can delete every backup at Offsite S3.")).toBeTruthy()
    const field = within(dialog).getByLabelText("Repository password")
    expect(document.getElementById(field.getAttribute("aria-describedby")!)?.textContent).toBe("It is in the recovery kit. Reveal recovery kit shows it while the host is online.")
    await paste(user, PASTED)
    settle()
    await apply(user)
    await waitFor(() => expect(toasts()).toContain("Offsite S3 set up again"))
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    expect(planned).toEqual([{ action: "backups.repo.adopt", input: { hostId: "h1", destination: "dst-01", password: PASTED } }])
    expect(taken(calls)).toBe(0)
    expect(document.body.innerHTML).not.toContain(PASTED)
    for (const gone of ["Password not held by Darkpanel", "No new credentials", "Set up again"]) expect(screen.queryByText(gone)).toBeNull()
    // The header of the tab, or the heading of the card when the new list came late.
    await waitFor(() => expect(["Backups", "Repository"]).toContain(document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.textContent))
  })

  test("a wrong password is told at its field, and leaving gives the focus back to the button", async () => {
    const { planned } = rig(["backups.wrong_password"])
    const user = userEvent.setup()
    await open(user)
    await paste(user, "wrong")
    await apply(user)
    const alert = await screen.findByText(/^The password does not open the repository named web-1 at the destination\./)
    const field = (await screen.findByLabelText("Repository password")) as HTMLInputElement
    expect([field.value, field.getAttribute("aria-invalid"), field.getAttribute("aria-describedby")]).toEqual(["", "true", alert.id])
    await user.keyboard("{Escape}")
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Set up again: Offsite S3" })))
    expect(planned).toHaveLength(1)
  })

  test("says when the location is needed, and a refusal stands at its field with the way out", async () => {
    const inputs: unknown[] = []
    rig(["done"], {
      [ADOPT]: (c) => {
        const { input } = c.body as { input: { location?: string } }
        inputs.push(input)
        return input.location === undefined ? invalid("/location", locationRefusal) : { body: makePlan("backups.repo.adopt") }
      },
    })
    const user = userEvent.setup()
    await open(user)
    const dialog = await screen.findByRole("dialog", { name: AGAIN })
    const [password, place] = [within(dialog).getByLabelText("Repository password"), within(dialog).getByLabelText("Location (optional)")] as [HTMLInputElement, HTMLInputElement]
    expect(described(place)).toBe(WHERE)
    await paste(user, PASTED)
    await waitFor(() => expect(described(place)).toBe(locationRefusal))
    await waitFor(() => expect(document.activeElement).toBe(place))
    expect([place, password].map((f) => f.getAttribute("aria-invalid"))).toEqual(["true", "false"])
    expect(password.value).toBe(PASTED)
    await user.type(place, OLDER)
    expect(described(place)).toBe(WHERE)
    await user.click(within(dialog).getByRole("button", { name: "Set up again" }))
    await apply(user)
    await waitFor(() => expect(toasts()).toContain("Offsite S3 set up again"))
    expect(inputs).toEqual([
      { hostId: "h1", destination: "dst-01", password: PASTED },
      { hostId: "h1", destination: "dst-01", password: PASTED, location: OLDER },
    ])
  })

  test.each([
    ["a password it does not take", invalid("/password", "the controller already holds this repository's password"), "Repository password", "the controller already holds this repository's password"],
    ["a password it finds missing", invalid("/password", "is required"), "Repository password", "The password is required"],
    [
      "a location of another destination",
      invalid("/location", "is not a host's repository at destination Offsite S3"),
      "Location (optional)",
      "The location is not a host's repository at destination Offsite S3. One there begins with s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel/. If the destination was moved after the backup Darkpanel was restored from, move it there again first.",
    ],
  ])("tells %s at its field", async (_what, answer, label, text) => {
    rig([], { [ADOPT]: answer })
    const user = userEvent.setup()
    await open(user)
    await paste(user, PASTED)
    const field = await screen.findByLabelText(label)
    await waitFor(() => expect(described(field)).toBe(text))
    await waitFor(() => expect(document.activeElement).toBe(field))
  })

  test("a refusal of no field stays in the form, and a cancelled code says nothing", async () => {
    const moved = "the repository of web-1 is not where destination Offsite S3 is; if the destination was moved after the backup this controller was restored from, move it there again first"
    let answer = problem(403, "auth.step_up_required", "enter an authenticator code to continue")
    rig([], { [ADOPT]: () => answer })
    const user = userEvent.setup()
    await open(user)
    await paste(user, PASTED)
    await user.click(within(await screen.findByRole("dialog", { name: "Enter your authenticator code" })).getByRole("button", { name: "Cancel" }))
    const dialog = await screen.findByRole("dialog", { name: AGAIN })
    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Set up again" }).getAttribute("aria-disabled")).not.toBe("true"))
    expect(within(dialog).queryByRole("alert")).toBeNull()
    answer = problem(409, "plan.state_changed", moved)
    await user.click(within(dialog).getByRole("button", { name: "Set up again" }))
    expect((await within(dialog).findByRole("alert")).textContent).toBe(moved)
    expect((within(dialog).getByLabelText("Repository password") as HTMLInputElement).value).toBe(PASTED)
  })

  test("one closed while it runs says how it ended, and promises no kit", async () => {
    const { finish, settle } = rig(["running"])
    const user = userEvent.setup()
    await open(user)
    await paste(user, PASTED)
    await apply(user)
    await screen.findByRole("link", { name: "View change" })
    await user.keyboard("{Escape}")
    await waitFor(() => expect(toasts()).toEqual(["Still setting up the repository"]))
    expect(screen.queryByText(/recovery kit opens/)).toBeNull()
    settle()
    await finish("c1", "done")
    await waitFor(() => expect(toasts()).toContain("Offsite S3 set up again"))
  })

  test("a host whose password is held gains the credentials only", async () => {
    const held = destinationsRestored.map((d) => ({ ...d, withoutPassword: [] }))
    setup([], { [LIST]: ok({ destinations: held }) }, reposDefault)
    await open(userEvent.setup())
    expect(await screen.findByText("Darkpanel then sends this host new credentials. The plans stay.")).toBeTruthy()
    expect(screen.queryByText("Password not held by Darkpanel")).toBeNull()
  })
})
