import { useState } from "react"
import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { afterEach, describe, expect, test, vi } from "vitest"
import { changeQueryKey } from "@/api/client"
import type { Change, Scope } from "@/api/types"
import { StepUpProvider } from "@/components/step-up-dialog"
import { instanceCreated, instanceDetail, instanceDetailMarked, instanceDetailWorst, instancesDefault, instancesUnhealthy, superuserPassword, userPassword } from "@/modules/m12-fixtures"
import { makeChange, makeHost, makePlan, renderWithProviders, stubFetch, type FetchCall, type StubHandler, type StubResponse } from "@/test/utils"
import DatabasesRoutes from "./routes"

const HOST = "POST /api/v1/hosts/h1/actions"
const LIST = `${HOST}/databases.instance.list/v1/read`
const GET = `${HOST}/databases.instance.get/v1/read`
const REVEAL = `${HOST}/databases.superuser.reveal/v1/reveal`
const ok = (output: unknown): StubResponse => ({ body: { output } })
const problem = (status: number, code: string, detail: string, errors?: { path: string; message: string }[]): StubResponse => ({ status, body: { type: "about:blank", title: detail, status, detail, code, errors } })

const ACTIONS = [
  "databases.instance.create",
  "databases.instance.start",
  "databases.instance.stop",
  "databases.instance.restart",
  "databases.instance.update",
  "databases.instance.autoupdate",
  "databases.instance.remove",
  "databases.volume.delete",
  "databases.database.create",
  "databases.database.drop",
  "databases.user.create",
  "databases.user.drop",
  "databases.user.reset-password",
]
// What each typed phrase is, by the input it repeats.
const PHRASE: Record<string, string> = { "databases.instance.remove": "name", "databases.volume.delete": "volume", "databases.database.drop": "database", "databases.user.drop": "user" }
const STEP_UP = new Set(["databases.user.create", "databases.user.reset-password"])

type Ends = "completed" | "applying" | "failed"

interface Options {
  scope?: Scope
  // How the changes end, in the order the page applies them.
  ends?: Ends[]
  output?: StubHandler
  routes?: Record<string, StubHandler>
  stepUp?: boolean
}

// Hosts keeps the tab mounted when the host changes.
function Hosts() {
  const [host, setHost] = useState("h1")
  return (
    <>
      <button onClick={() => setHost("h2")}>Next host</button>
      <DatabasesRoutes hostId={host} />
    </>
  )
}

let ids = 0

// setup renders the tab; every action plans and applies.
function setup({ scope = "admin", ends = [], output = { body: { value: instanceCreated } }, routes = {}, stepUp = false }: Options = {}) {
  const planned: { action: string; input: Record<string, unknown> }[] = []
  const changes: { change: Change; end: Ends }[] = []
  const start = ids
  let elevated = !stepUp
  const answers: Record<string, StubHandler> = {}
  for (const action of ACTIONS) {
    answers[`${HOST}/${action}/v1/plan`] = (c) => {
      if (STEP_UP.has(action) && !elevated) return problem(403, "auth.step_up_required", "enter an authenticator code to continue")
      const { input } = c.body as { input: Record<string, unknown> }
      planned.push({ action, input })
      const phrase = PHRASE[action]
      return { body: makePlan(action, { hostId: "h1", confirmation: phrase === undefined ? null : String(input[phrase]) }) }
    }
    answers[`${HOST}/${action}/v1/apply`] = () => {
      ids++
      changes.push({ change: makeChange(action, null, { id: `d${ids}`, hostId: "h1", class: "compensable", state: "applying" }), end: ends[changes.length] ?? "completed" })
      return { status: 202, body: changes[changes.length - 1]!.change }
    }
  }
  for (let i = 0; i < 4; i++) {
    const id = `d${start + i + 1}`
    answers[`GET /api/v1/changes/${id}`] = () => {
      const { change, end } = changes[i]!
      return { body: { ...change, state: end, error: end === "failed" ? { code: "unavailable", message: "container darkpanel-db-app stopped" } : null } }
    }
    answers[`POST /api/v1/changes/${id}/output`] = output
  }
  const calls = stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost()] }),
    "GET /api/v1/hosts/h1/modules/databases/availability": { body: { module: "databases", available: true, reason: null, actions: [] } },
    "POST /api/v1/auth/step-up": () => {
      elevated = true
      return { status: 204 }
    },
    [LIST]: ok(instancesDefault),
    [GET]: ok(instanceDetail),
    ...answers,
    ...routes,
  })
  const ui = (
    <StepUpProvider>
      <Hosts />
      <Toaster />
    </StepUpProvider>
  )
  const { client } = renderWithProviders(ui, { hostScope: scope })
  const finish = async (n: number, end: Ends) => {
    changes[n]!.end = end
    await client.invalidateQueries({ queryKey: changeQueryKey(changes[n]!.change.id) })
  }
  return { calls, planned, finish, client, user: userEvent.setup() }
}

type User = ReturnType<typeof userEvent.setup>

const taken = (calls: FetchCall[]) => calls.filter((c) => c.path.endsWith("/output")).length
const gone = () => waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
const valueOf = (dialog: HTMLElement, label: string) => (within(dialog).getByLabelText(label) as HTMLInputElement).value

async function press(user: User, name: string | RegExp) {
  const button = await screen.findByRole("button", { name })
  await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false))
  await user.click(button)
}

async function menu(user: User, of: string, item: string) {
  await press(user, `Actions for ${of}`)
  await user.click(await screen.findByRole("menuitem", { name: item }))
}

async function openSheet(user: User, name: string) {
  await press(user, name)
  return screen.findByRole("dialog", { name })
}

async function applyIt(user: User) {
  await press(user, /^(Apply|Delete|Drop|Remove)$/)
}

async function fillCreate(user: User, over: Partial<Record<"name" | "database" | "owner" | "port" | "memory", string>> = {}) {
  await press(user, "Add database instance")
  const form = await screen.findByRole("dialog", { name: "Add a database instance on web-1" })
  await user.type(within(form).getByLabelText("Name"), over.name ?? "app")
  await user.type(within(form).getByLabelText("First database"), over.database ?? "app")
  await user.type(within(form).getByLabelText("Its owner"), over.owner ?? "app_owner")
  if (over.port !== undefined) await user.type(within(form).getByLabelText("Loopback port (optional)"), over.port)
  if (over.memory !== undefined) await user.type(within(form).getByLabelText("Memory limit in MiB (optional)"), over.memory)
  return form
}

const passwordOf = (name: string) => screen.findByRole("dialog", { name: new RegExp(`^Password for ${name} on [a-z-]+$`) })

afterEach(() => {
  toast.dismiss()
  vi.unstubAllGlobals()
})

describe("the instances", () => {
  test("shows engine, state, size, port and last dump of each, and the kept volumes", async () => {
    setup()
    const shop = await screen.findByRole("row", { name: /^shop-db/ })
    for (const text of ["PostgreSQL 17.2", "Running", "Healthy", "774 MiB", "127.0.0.1:15432"]) expect(within(shop).getByText(text)).toBeTruthy()
    const analytics = screen.getByRole("row", { name: /^analytics/ })
    for (const text of ["MySQL 8.4.3", "Not published", "Never"]) expect(within(analytics).getByText(text)).toBeTruthy()
    expect(within(screen.getByRole("table", { name: "Kept data volumes" })).getByText("darkpanel-db-legacy-data")).toBeTruthy()
  })

  test("says why a size is unknown and names every state", async () => {
    setup({ routes: { [LIST]: ok({ ...instancesDefault, instances: [...instancesUnhealthy, { ...instancesUnhealthy[1]!, name: "gone", state: "missing" }], keptVolumes: [] }) } })
    expect(await screen.findByText("Unhealthy")).toBeTruthy()
    const exited = screen.getByRole("row", { name: /^analytics/ })
    expect(within(exited).getByText("Exited")).toBeTruthy()
    expect(within(exited).getByText("Unknown")).toBeTruthy()
    expect(within(exited).getByRole("button", { name: "Why the size of analytics is unknown" })).toBeTruthy()
    expect(within(screen.getByRole("row", { name: /^gone/ })).getByText("No container")).toBeTruthy()
    expect(screen.queryByText("Kept data volumes")).toBeNull()
  })

  test("where Compose cannot run, says why and disables what needs it", async () => {
    const issue = { reason: "/usr/local/lib/docker/cli-plugins/docker-compose is owned by uid 1000, not root", command: "sudo rm /usr/local/lib/docker/cli-plugins/docker-compose" }
    const [first, exited] = [instancesDefault.instances[0]!, instancesUnhealthy[1]!]
    const instances = [first, exited, { ...exited, name: "gone", state: "missing" }]
    const { user } = setup({ routes: { [LIST]: ok({ ...instancesDefault, instances, composeIssue: issue }) } })
    expect(await screen.findByText(`${issue.reason}.`)).toBeTruthy()
    expect(screen.getByText(issue.command)).toBeTruthy()
    expect((screen.getByRole("button", { name: "Add database instance" }) as HTMLButtonElement).disabled).toBe(true)
    const off = async (of: string) => {
      await press(user, `Actions for ${of}`)
      const items = await screen.findAllByRole("menuitem")
      const names = items.filter((i) => i.getAttribute("aria-disabled") === "true").map((i) => i.textContent)
      await user.keyboard("{Escape}")
      await waitFor(() => expect(screen.queryByRole("menu")).toBeNull())
      return names
    }
    expect(await off(first.name)).toEqual(["Update", "Remove"])
    expect(await off(exited.name)).toEqual(["Remove"])
    expect(await off("gone")).toEqual(["Start"])
    const sheet = await openSheet(user, exited.name)
    expect(within(sheet).getByText("Compose cannot run on this host")).toBeTruthy()
    expect((within(sheet).getByRole("button", { name: "Start" }) as HTMLButtonElement).disabled).toBe(false)
    expect((within(sheet).getByRole("button", { name: "Remove" }) as HTMLButtonElement).disabled).toBe(true)
  })

  test("a failed read has Retry", async () => {
    let fail = true
    const { user } = setup({ routes: { [LIST]: () => (fail ? problem(503, "unavailable", "the host is offline") : ok(instancesDefault)) } })
    expect(await screen.findByText("Couldn't load the database instances: the host is offline")).toBeTruthy()
    fail = false
    await press(user, "Retry")
    expect(await screen.findByRole("table", { name: "Database instances" })).toBeTruthy()
  })

  test.each<[Scope, string[]]>([
    ["admin", ["Add database instance"]],
    ["operate", []],
    ["read", []],
  ])("with none, %s is offered %j", async (scope, offered) => {
    setup({ scope, routes: { [LIST]: ok({ instances: [], keptVolumes: [], offered: instancesDefault.offered }) } })
    const empty = (await screen.findByText("No database instances yet")).closest("div")!
    expect(within(empty).queryAllByRole("button").map((b) => b.textContent)).toEqual(offered)
    expect(screen.queryAllByRole("button", { name: /^Add/ })).toHaveLength(offered.length)
  })
})

describe("roles", () => {
  test("a viewer reads everything and is offered no action and no password", async () => {
    const { user, calls } = setup({ scope: "read" })
    await screen.findByRole("table", { name: "Database instances" })
    expect(screen.queryByRole("button", { name: /^(Actions|Add|Delete)/ })).toBeNull()
    const sheet = await openSheet(user, "shop-db")
    expect(await within(sheet).findByRole("table", { name: "Users" })).toBeTruthy()
    expect(within(sheet).getByText("shop (read-only), shop_staging (read-only)")).toBeTruthy()
    expect(within(sheet).getAllByRole("button").map((b) => b.getAttribute("aria-label") ?? b.textContent)).toEqual(["Copy: Add to its Compose file", "Close"])
    expect(calls.some((c) => c.path.includes("reveal"))).toBe(false)
  })

  test("a viewer is not offered to start a stopped instance", async () => {
    const { user } = setup({ scope: "read", routes: { [LIST]: ok({ ...instancesDefault, instances: instancesUnhealthy }) } })
    const sheet = await openSheet(user, "analytics")
    expect(within(sheet).getByText("The instance is not running, so its databases and users cannot be read.")).toBeTruthy()
    expect(within(sheet).getAllByRole("button").map((b) => b.getAttribute("aria-label") ?? b.textContent)).toEqual(["Copy: Add to its Compose file", "Close"])
  })

  test("an operator starts, stops, restarts and updates, and no more", async () => {
    const { user } = setup({ scope: "operate", routes: { [LIST]: ok({ ...instancesDefault, instances: [instancesDefault.instances[0]!, instancesUnhealthy[1]!] }) } })
    const items = async (of: string) => {
      await press(user, `Actions for ${of}`)
      const names = (await screen.findAllByRole("menuitem")).map((i) => i.textContent)
      await user.keyboard("{Escape}")
      await waitFor(() => expect(screen.queryByRole("menu")).toBeNull())
      return names
    }
    expect(await items("shop-db")).toEqual(["Stop", "Restart", "Update"])
    expect(await items("analytics")).toEqual(["Start"])
    expect(screen.queryByRole("button", { name: /^(Add|Delete)/ })).toBeNull()
    const sheet = await openSheet(user, "analytics")
    expect(within(sheet).getByRole("button", { name: "Start" })).toBeTruthy()
    for (const name of ["Remove", "Reveal superuser password"]) expect(within(sheet).queryByRole("button", { name })).toBeNull()
  })

  test.each<[string, string, object]>([
    ["Stop", "databases.instance.stop", { name: "shop-db" }],
    ["Restart", "databases.instance.restart", { name: "shop-db" }],
    ["Update", "databases.instance.update", { name: "shop-db" }],
  ])("%s goes through the change dialog and says when it is done", async (item, action, input) => {
    const { user, planned, calls } = setup({ scope: "operate" })
    await menu(user, "shop-db", item)
    const reads = calls.filter((c) => c.path.includes("instance.list")).length
    await applyIt(user)
    expect(await screen.findByTestId("change-done")).toBeTruthy()
    expect(planned).toEqual([{ action, input }])
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toMatch(/^shop-db /))
    await waitFor(() => expect(calls.filter((c) => c.path.includes("instance.list")).length).toBeGreaterThan(reads))
  })
})

describe("a new instance", () => {
  test("offers the engines and versions the host does, the newest first picked", async () => {
    const { user, planned } = setup()
    const form = await fillCreate(user)
    expect(within(form).getByRole("combobox", { name: "Version" }).textContent).toContain("19")
    await user.click(within(form).getByRole("combobox", { name: "Engine" }))
    await user.click(await screen.findByRole("option", { name: "MySQL" }))
    expect(within(form).getByRole("combobox", { name: "Version" }).textContent).toContain("9.7")
    await waitFor(() => expect(screen.queryByRole("option")).toBeNull())
    await user.click(within(form).getByRole("combobox", { name: "Version" }))
    expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual(["8.4", "9.7"])
    await user.click(screen.getByRole("option", { name: "8.4" }))
    await press(user, "Review change")
    await screen.findByRole("button", { name: "Apply" })
    expect(planned).toEqual([{ action: "databases.instance.create", input: { name: "app", engine: "mysql", major: "8.4", database: "app", owner: "app_owner" } }])
  })

  test.each<[string, Parameters<typeof fillCreate>[1], string, string]>([
    ["a name with capitals", { name: "Shop_DB" }, "Name", "Use lower case letters, digits and hyphens"],
    ["a name that starts with a hyphen", { name: "-app" }, "Name", "Start with a letter or a digit"],
    ["a name of 32 characters", { name: "a".repeat(32) }, "Name", "Use at most 31 characters"],
    ["a name taken", { name: "shop-db" }, "Name", "shop-db already exists"],
    ["a name a kept volume blocks", { name: "legacy" }, "Name", "A kept data volume blocks legacy; delete it first"],
    ["a database name with a hyphen", { database: "my-app" }, "First database", "Use lower case letters, digits and underscores"],
    ["an owner that starts with a digit", { owner: "1app" }, "Its owner", "Start with a letter or an underscore"],
    ["a port below 1024", { port: "1023" }, "Loopback port (optional)", "Use a port from 1024 to 65535"],
    ["a port above 65535", { port: "65536" }, "Loopback port (optional)", "Use a port from 1024 to 65535"],
    ["another instance's port", { port: "15432" }, "Loopback port (optional)", "shop-db already uses port 15432"],
    ["too little memory", { memory: "255" }, "Memory limit in MiB (optional)", "Use 256 to 65536"],
  ])("%s is refused at its field, before any plan", async (_, over, label, text) => {
    const { user, planned } = setup()
    const form = await fillCreate(user, over)
    const field = within(form).getByLabelText(label)
    expect(field.getAttribute("aria-invalid")).toBe("true")
    expect(document.getElementById(field.getAttribute("aria-describedby")!)?.textContent).toBe(text)
    await press(user, "Review change")
    await waitFor(() => expect(document.activeElement).toBe(field))
    expect(planned).toEqual([])
  })

  test("a MySQL owner has at most 32 characters", async () => {
    const { user } = setup()
    const form = await fillCreate(user, { owner: "a".repeat(33) })
    expect(within(form).queryByText("Use at most 32 characters")).toBeNull()
    await user.click(within(form).getByRole("combobox", { name: "Engine" }))
    await user.click(await screen.findByRole("option", { name: "MySQL" }))
    expect(within(form).getByText("Use at most 32 characters")).toBeTruthy()
  })

  test("an empty form says what is missing only once it is sent", async () => {
    const { user, planned } = setup()
    await press(user, "Add database instance")
    expect(screen.queryByText("Enter a name")).toBeNull()
    await press(user, "Review change")
    expect(await screen.findAllByText("Enter a name")).toHaveLength(3)
    expect(planned).toEqual([])
  })

  test("a port the host refuses shows at its field and the form keeps what was typed", async () => {
    const refusal = problem(400, "request.invalid_input", "port 15500 is in use on this host", [{ path: "/loopbackPort", message: "port 15500 is in use on this host" }])
    const { user } = setup({ routes: { [`${HOST}/databases.instance.create/v1/plan`]: refusal } })
    const form = await fillCreate(user, { port: "15500", memory: "1024" })
    await press(user, "Review change")
    const field = within(form).getByLabelText("Loopback port (optional)")
    await waitFor(() => expect(field.getAttribute("aria-invalid")).toBe("true"))
    expect(within(form).getByText("port 15500 is in use on this host")).toBeTruthy()
    expect(valueOf(form, "Name")).toBe("app")
    await user.type(field, "{Backspace}1")
    expect(within(form).queryByText("port 15500 is in use on this host")).toBeNull()
  })

  test("a refusal of no field shows in the form", async () => {
    const { user } = setup({ routes: { [`${HOST}/databases.instance.create/v1/plan`]: problem(409, "databases.volume_exists", "the volume darkpanel-db-app-data exists") } })
    const form = await fillCreate(user)
    await press(user, "Review change")
    expect((await within(form).findByRole("alert")).textContent).toBe("the volume darkpanel-db-app-data exists")
  })

  test("ends in the owner's password, shown once and dropped on Done", async () => {
    const { user, planned, calls } = setup()
    await fillCreate(user, { port: "15500", memory: "1024" })
    await press(user, "Review change")
    await applyIt(user)
    const dialog = await passwordOf("app_owner")
    expect(planned[0]!.input).toEqual({ name: "app", engine: "postgres", major: "19", database: "app", owner: "app_owner", loopbackPort: 15500, memoryMiB: 1024 })
    expect(valueOf(dialog, "Password")).toBe(instanceCreated.password)
    expect(valueOf(dialog, "Connection string")).toBe(instanceCreated.connectionString)
    expect(within(dialog).getByRole("group", { name: "Add to its Compose file" }).textContent).toContain("networks: [default, darkpanel-data]")
    expect(within(dialog).getByText("This is the only time Darkpanel shows this password. Copy it now.")).toBeTruthy()
    expect(within(dialog).getByRole("button", { name: "Copy password" })).toBeTruthy()
    await user.click(within(dialog).getByRole("button", { name: "Done" }))
    await gone()
    expect(document.body.innerHTML).not.toContain(instanceCreated.password)
    expect(taken(calls)).toBe(1)
  })

  test("closed while it runs, it says so and still opens the password", async () => {
    const { user, finish, calls } = setup({ ends: ["applying"] })
    await fillCreate(user)
    await press(user, "Review change")
    await applyIt(user)
    await screen.findByRole("link", { name: "View change" })
    await user.keyboard("{Escape}")
    await gone()
    expect(document.querySelector(".dr-toast-title")?.textContent).toBe("Still running: Add the database instance app")
    expect(taken(calls)).toBe(0)
    await finish(0, "completed")
    expect(valueOf(await passwordOf("app_owner"), "Password")).toBe(instanceCreated.password)
    expect(taken(calls)).toBe(1)
  })

  test("a failure takes no password and gives the form back", async () => {
    const { user, calls } = setup({ ends: ["failed"] })
    await fillCreate(user)
    await press(user, "Review change")
    await applyIt(user)
    expect(await screen.findByText("container darkpanel-db-app stopped")).toBeTruthy()
    await user.keyboard("{Escape}")
    const form = await screen.findByRole("dialog", { name: "Add a database instance on web-1" })
    expect(valueOf(form, "First database")).toBe("app")
    expect(taken(calls)).toBe(0)
  })

  test("a failure after the dialog was closed is told", async () => {
    const { user, finish, calls } = setup({ ends: ["applying"] })
    await fillCreate(user)
    await press(user, "Review change")
    await applyIt(user)
    await screen.findByRole("link", { name: "View change" })
    await user.keyboard("{Escape}")
    await gone()
    await finish(0, "failed")
    await waitFor(() => expect([...document.querySelectorAll(".dr-toast-title")].map((t) => t.textContent)).toContain("Failed: Add the database instance app"))
    expect(taken(calls)).toBe(0)
  })
})

describe("a password that cannot be shown", () => {
  const taken404 = problem(404, "change.not_found", "no output")

  test("shown before, it offers a reset of that user", async () => {
    const { user, planned } = setup({ output: taken404 })
    await fillCreate(user)
    await press(user, "Review change")
    await applyIt(user)
    const dialog = await passwordOf("app_owner")
    expect(within(dialog).getByText("This password was already shown. Reset the password to get a new one.")).toBeTruthy()
    expect(within(dialog).queryByRole("textbox")).toBeNull()
    await user.click(within(dialog).getByRole("button", { name: "Reset password" }))
    expect(await screen.findByRole("dialog", { name: "Reset the password of app_owner" })).toBeTruthy()
    await waitFor(() => expect(planned[1]).toEqual({ action: "databases.user.reset-password", input: { name: "app", user: "app_owner" } }))
  })

  test("a read that failed can be tried again", async () => {
    let answers = 0
    const { user } = setup({ output: () => (answers++ === 0 ? problem(503, "unavailable", "the controller is busy") : { body: { value: instanceCreated } }) })
    await fillCreate(user)
    await press(user, "Review change")
    await applyIt(user)
    const dialog = await passwordOf("app_owner")
    expect(within(dialog).getByText("Couldn't read the password: the controller is busy")).toBeTruthy()
    await user.click(within(dialog).getByRole("button", { name: "Try again" }))
    await waitFor(() => expect(valueOf(dialog, "Password")).toBe(instanceCreated.password))
  })
})

test("a password that comes while a form is open waits until it closes", async () => {
  const { user, finish } = setup({ ends: ["applying"] })
  await fillCreate(user)
  await press(user, "Review change")
  await applyIt(user)
  await screen.findByRole("link", { name: "View change" })
  await user.keyboard("{Escape}")
  await gone()
  await menu(user, "shop-db", "Automatic updates")
  await finish(0, "completed")
  await waitFor(() => expect(vi.mocked(fetch).mock.calls.some(([u]) => String(u).endsWith("/output"))).toBe(true))
  expect(screen.queryByRole("dialog", { name: /^Password for app_owner/ })).toBeNull()
  await user.keyboard("{Escape}")
  expect(valueOf(await passwordOf("app_owner"), "Password")).toBe(instanceCreated.password)
})

test("a password does not follow to the next host", async () => {
  const { user } = setup()
  await fillCreate(user)
  await press(user, "Review change")
  await applyIt(user)
  await passwordOf("app_owner")
  await user.click(screen.getByText("Next host"))
  await gone()
  expect(document.body.innerHTML).not.toContain(instanceCreated.password)
})

describe("the instance sheet", () => {
  test("shows how to connect, the databases, the users and the update window", async () => {
    const { user, calls } = setup()
    const sheet = await openSheet(user, "shop-db")
    expect(within(sheet).getByText("PostgreSQL 17.2, running and healthy")).toBeTruthy()
    expect(within(sheet).getByText("darkpanel-db-shop-db:5432")).toBeTruthy()
    expect(within(sheet).getByText("127.0.0.1:15432")).toBeTruthy()
    expect(within(sheet).getByText("A container reaches the instance only on the network darkpanel-data.")).toBeTruthy()
    expect(within(sheet).getByRole("group", { name: "Add to its Compose file" }).textContent).toContain("external: true")
    expect(within(await within(sheet).findByRole("table", { name: "Databases" })).getByText("753 MiB")).toBeTruthy()
    expect(within(sheet).getByText("shop (owner)")).toBeTruthy()
    expect(within(sheet).getByText("Daily from 03:00 to 05:00 on the host's clock")).toBeTruthy()
    expect(calls.filter((c) => c.path.includes("instance.get")).map((c) => c.body)).toEqual([{ input: { name: "shop-db" } }])
  })

  test("a stopped instance is not asked for its databases and offers Start", async () => {
    const { user, calls, planned } = setup({ routes: { [LIST]: ok({ ...instancesDefault, instances: instancesUnhealthy }) } })
    const sheet = await openSheet(user, "analytics")
    expect(within(sheet).getByText("MySQL 8.4.3, stopped")).toBeTruthy()
    expect(within(sheet).getByText("The instance is not running. Start it to see its databases and users.")).toBeTruthy()
    expect(within(sheet).getByText("darkpanel-db-analytics:3306")).toBeTruthy()
    expect(within(sheet).getByText("Not published")).toBeTruthy()
    expect(within(sheet).queryByRole("table")).toBeNull()
    await user.click(within(sheet).getByRole("button", { name: "Start" }))
    await waitFor(() => expect(planned).toEqual([{ action: "databases.instance.start", input: { name: "analytics" } }]))
    expect(calls.some((c) => c.path.includes("instance.get"))).toBe(false)
  })

  test("an engine that does not answer shows why and has Retry", async () => {
    let fail = true
    const { user } = setup({ routes: { [GET]: () => (fail ? problem(503, "unavailable", "instance shop-db did not answer") : ok(instanceDetail)) } })
    const sheet = await openSheet(user, "shop-db")
    expect(await within(sheet).findByText("Couldn't load the databases and users: instance shop-db did not answer")).toBeTruthy()
    fail = false
    await user.click(within(sheet).getByRole("button", { name: "Retry" }))
    expect(await within(sheet).findByRole("table", { name: "Users" })).toBeTruthy()
  })

  test("a read that fails after it answered says so, has Retry, and keeps the list and the sheet", async () => {
    let fail = false
    const answer = (output: unknown) => () => (fail ? problem(503, "unavailable", "the host is offline") : ok(output))
    const { user, client } = setup({ routes: { [LIST]: answer(instancesDefault), [GET]: answer(instanceDetail) } })
    const table = await screen.findByRole("table", { name: "Database instances" })
    const sheet = await openSheet(user, "shop-db")
    const users = await within(sheet).findByRole("table", { name: "Users" })
    fail = true
    await act(() => client.invalidateQueries({ queryKey: ["resource", "h1"] }))
    const error = await within(sheet).findByText("Couldn't load the databases and users: the host is offline")
    expect(await screen.findByText("Couldn't load the database instances: the host is offline")).toBeTruthy()
    expect([table.isConnected, users.isConnected]).toEqual([true, true])
    fail = false
    await user.click(within(sheet).getByRole("button", { name: "Retry" }))
    await waitFor(() => expect(error.isConnected).toBe(false))
    expect(users.isConnected).toBe(true)
  })

  test("one that was stopped since says nothing of a read that failed before", async () => {
    let list: unknown = instancesDefault
    const { user, client } = setup({ routes: { [LIST]: () => ok(list), [GET]: problem(503, "unavailable", "instance shop-db did not answer") } })
    const sheet = await openSheet(user, "shop-db")
    expect(await within(sheet).findByRole("alert")).toBeTruthy()
    list = { ...instancesDefault, instances: [{ ...instancesDefault.instances[0]!, state: "exited", health: "" }] }
    await act(() => client.invalidateQueries({ queryKey: ["resource", "h1"] }))
    expect(await within(sheet).findByText("The instance is not running. Start it to see its databases and users.")).toBeTruthy()
    expect(within(sheet).queryByRole("alert")).toBeNull()
  })

  test("an instance without a database or a user says so, and a database comes first", async () => {
    const { user } = setup({ routes: { [GET]: ok({ ...instanceDetail, databases: [], users: [] }) } })
    const sheet = await openSheet(user, "shop-db")
    for (const text of ["No databases yet.", "No users yet.", "Add a database first; a user is given access to one."]) expect(await within(sheet).findByText(text)).toBeTruthy()
    expect(within(sheet).queryByRole("table")).toBeNull()
    expect(within(sheet).getByRole("button", { name: "Add database" })).toBeTruthy()
    expect(within(sheet).queryByRole("button", { name: "Add user" })).toBeNull()
  })

  test("names of 60 characters keep their full text in a tooltip", async () => {
    const long = (prefix: string) => prefix.padEnd(60, "_segment")
    const { user } = setup({ routes: { [GET]: ok({ ...instanceDetail, databases: [{ name: long("db"), bytes: 1 }], users: [{ name: long("user"), grants: [] }] }) } })
    const sheet = await openSheet(user, "shop-db")
    for (const name of [long("db"), long("user")]) expect((await within(sheet).findByTitle(name)).textContent).toBe(name)
  })

  test("a name the module's actions do not take has none", async () => {
    const { user } = setup({ routes: { [GET]: ok(instanceDetailWorst) } })
    const sheet = await openSheet(user, "shop-db")
    const legacy = await within(sheet).findByRole("row", { name: /^Legacy-Shop/ })
    expect(within(legacy).queryByRole("button")).toBeNull()
    expect(within(within(sheet).getByRole("row", { name: /^App-User/ })).queryByRole("button")).toBeNull()
    expect(within(sheet).getByText("No access")).toBeTruthy()
  })

  test.each(["admin", "read"] as const)("marks a superuser and a user that a restore left, and offers nothing for them, to %s", async (scope) => {
    const { user } = setup({ scope, routes: { [GET]: ok(instanceDetailMarked) } })
    const sheet = await openSheet(user, "shop-db")
    const row = async (name: RegExp) => {
      const found = await within(sheet).findByRole("row", { name })
      return [found.querySelector("[data-status]")?.textContent, within(found).queryAllByRole("button").length]
    }
    expect(await row(/^dba/)).toEqual(["Superuser", 0])
    expect(await row(/^darkpanel-restore-/)).toEqual(["Temporary, made by a restore", 0])
    expect(await row(/^reporting/)).toEqual([undefined, scope === "admin" ? 2 : 0])
  })

  test("adds a database, and refuses one that is there", async () => {
    const { user, planned } = setup()
    await openSheet(user, "shop-db")
    await press(user, "Add database")
    const form = await screen.findByRole("dialog", { name: "Add a database to shop-db" })
    await user.type(within(form).getByLabelText("Name"), "shop")
    expect(within(form).getByText("shop already exists")).toBeTruthy()
    await user.type(within(form).getByLabelText("Name"), "_eu")
    await press(user, "Review change")
    await applyIt(user)
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe("shop_eu added to shop-db"))
    expect(planned).toEqual([{ action: "databases.database.create", input: { name: "shop-db", database: "shop_eu" } }])
  })

  test("adds a user after the code and shows its password once", async () => {
    const { user, planned, calls } = setup({ stepUp: true, output: { body: { value: userPassword } } })
    await openSheet(user, "shop-db")
    await press(user, "Add user")
    const form = await screen.findByRole("dialog", { name: "Add a user to shop-db" })
    await user.type(within(form).getByLabelText("Name"), "billing")
    await user.click(within(form).getByRole("combobox", { name: "Database" }))
    await user.click(await screen.findByRole("option", { name: "shop_staging" }))
    await user.click(within(form).getByRole("radio", { name: "Owner" }))
    await press(user, "Review change")
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await press(user, "Verify")
    await applyIt(user)
    const dialog = await passwordOf("billing")
    expect(valueOf(dialog, "Password")).toBe(userPassword.password)
    expect(within(dialog).queryByLabelText("Connection string")).toBeNull()
    expect(within(dialog).queryByRole("group", { name: "Add to its Compose file" })).toBeNull()
    expect(planned).toEqual([{ action: "databases.user.create", input: { name: "shop-db", user: "billing", database: "shop_staging", access: "owner" } }])
    expect(taken(calls)).toBe(1)
  })

  test("reviews no user with another access than the one that stands there", async () => {
    let answer: (r: StubResponse) => void = () => {}
    const { user } = setup({ routes: { [`${HOST}/databases.user.create/v1/plan`]: () => new Promise<StubResponse>((resolve) => (answer = resolve)) } })
    await openSheet(user, "shop-db")
    await press(user, "Add user")
    const form = await screen.findByRole("dialog", { name: "Add a user to shop-db" })
    await user.type(within(form).getByLabelText("Name"), "billing")
    await press(user, "Review change")
    const send = await within(form).findByRole("button", { name: "Review change", busy: true })
    await user.click(within(form).getByRole("radio", { name: "Owner" }))
    expect(send.getAttribute("aria-busy")).toBe("false")
    await act(async () => answer({ body: makePlan("databases.user.create", { hostId: "h1" }) }))
    expect(screen.queryByRole("button", { name: "Apply" })).toBeNull()
  })

  test("a cancelled code leaves the user form as it was", async () => {
    const { user, planned } = setup({ stepUp: true })
    await openSheet(user, "shop-db")
    await press(user, "Add user")
    const form = await screen.findByRole("dialog", { name: "Add a user to shop-db" })
    await user.type(within(form).getByLabelText("Name"), "billing")
    await press(user, "Review change")
    const code = await screen.findByRole("dialog", { name: "Enter your authenticator code" })
    await user.click(within(code).getByRole("button", { name: "Cancel" }))
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Enter your authenticator code" })).toBeNull())
    expect(valueOf(form, "Name")).toBe("billing")
    expect(within(form).queryByRole("alert")).toBeNull()
    expect(planned).toEqual([])
  })

  test("resets a password after the code and shows the new one", async () => {
    const { user, planned } = setup({ stepUp: true, output: { body: { value: userPassword } } })
    await openSheet(user, "shop-db")
    await press(user, "Reset password of reporting")
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await press(user, "Verify")
    await applyIt(user)
    expect(valueOf(await passwordOf("reporting"), "Password")).toBe(userPassword.password)
    expect(planned).toEqual([{ action: "databases.user.reset-password", input: { name: "shop-db", user: "reporting" } }])
  })

  test("a press beside a new password does not take it away", async () => {
    const { user } = setup({ stepUp: true, output: { body: { value: userPassword } } })
    await openSheet(user, "shop-db")
    await press(user, "Reset password of reporting")
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await press(user, "Verify")
    await applyIt(user)
    const shown = await passwordOf("reporting")
    await userEvent.setup({ pointerEventsCheck: 0 }).click([...document.querySelectorAll<HTMLElement>(".dr-overlay-backdrop")].slice(-1)[0]!)
    expect(await passwordOf("reporting")).toBe(shown)
    expect(valueOf(shown, "Password")).toBe(userPassword.password)
  })

  test.each<[string, string, string, object]>([
    ["Drop database shop_staging", "shop_staging", "databases.database.drop", { name: "shop-db", database: "shop_staging" }],
    ["Drop user reporting", "reporting", "databases.user.drop", { name: "shop-db", user: "reporting" }],
  ])("%s asks for the name", async (button, phrase, action, input) => {
    const { user, planned } = setup()
    await openSheet(user, "shop-db")
    await press(user, button)
    const field = await screen.findByLabelText(`Type ${phrase} to confirm`)
    expect((screen.getByRole("button", { name: "Drop" }) as HTMLButtonElement).disabled).toBe(true)
    await user.type(field, phrase)
    await applyIt(user)
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe(`${phrase} dropped`))
    expect(planned).toEqual([{ action, input }])
  })
})

describe("the superuser password", () => {
  test("is revealed after the code and gone after Done", async () => {
    let asked = 0
    const { user } = setup({ routes: { [REVEAL]: () => (asked++ === 0 ? problem(403, "auth.step_up_required", "enter an authenticator code to continue") : { body: { value: superuserPassword } }) } })
    await openSheet(user, "shop-db")
    await press(user, "Reveal superuser password")
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await press(user, "Verify")
    const dialog = await screen.findByRole("dialog", { name: "Superuser password of shop-db" })
    expect(valueOf(dialog, "Password of postgres")).toBe(superuserPassword.password)
    await user.click(within(dialog).getByRole("button", { name: "Done" }))
    await waitFor(() => expect(document.body.innerHTML).not.toContain(superuserPassword.password))
    expect(screen.getByRole("dialog", { name: "shop-db" })).toBeTruthy()
  })

  test("Escape closes a dialog above the sheet and leaves the sheet", async () => {
    const { user } = setup({ routes: { [REVEAL]: { body: { value: superuserPassword } } } })
    await openSheet(user, "shop-db")
    for (const [button, dialog] of [["Reveal superuser password", "Superuser password of shop-db"], ["Drop user reporting", "Drop user reporting"], ["Add database", "Add a database to shop-db"]] as const) {
      await press(user, button)
      await screen.findByRole("dialog", { name: dialog })
      await user.keyboard("{Escape}")
      await waitFor(() => expect(screen.queryByRole("dialog", { name: dialog })).toBeNull())
      expect(screen.getByRole("dialog", { name: "shop-db" })).toBeTruthy()
    }
    await user.keyboard("{Escape}")
    await gone()
  })

  test("a refused reveal says why", async () => {
    const { user } = setup({ routes: { [REVEAL]: problem(503, "unavailable", "the host is offline") } })
    await openSheet(user, "shop-db")
    await press(user, "Reveal superuser password")
    expect(await screen.findByText("Couldn't reveal the superuser password: the host is offline")).toBeTruthy()
  })
})

const WAITS = "Automatic image updates wait: the Docker module is off"

describe("automatic updates", () => {
  test("a window under an hour is refused at its field, before any plan", async () => {
    const { user, planned } = setup()
    await menu(user, "shop-db", "Automatic updates")
    const form = await screen.findByRole("dialog", { name: "Automatic updates for shop-db" })
    expect(within(form).getByText("An update restarts the database")).toBeTruthy()
    const end = within(form).getByLabelText("To")
    await user.clear(end)
    await user.type(end, "03:30")
    expect(within(form).getByText("The window is at least 1 hour long")).toBeTruthy()
    await press(user, "Review change")
    await waitFor(() => expect(document.activeElement).toBe(end))
    expect(planned).toEqual([])
  })

  test("saves a window", async () => {
    const { user, planned } = setup()
    await menu(user, "analytics", "Automatic updates")
    const form = await screen.findByRole("dialog", { name: "Automatic updates for analytics" })
    expect(within(form).queryByRole("button", { name: "Turn off" })).toBeNull()
    await user.type(within(form).getByLabelText("From"), "23:30")
    await user.type(within(form).getByLabelText("To"), "00:30")
    await press(user, "Review change")
    await applyIt(user)
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe("Automatic updates for analytics saved"))
    expect(planned).toEqual([{ action: "databases.instance.autoupdate", input: { name: "analytics", start: "23:30", end: "00:30" } }])
  })

  test("with the Docker module off, the window and its form say that updates wait", async () => {
    const module = { id: "docker", version: 1, enabled: false, available: true, reason: null, checkedAt: null }
    const { user } = setup({ routes: { "POST /api/v1/actions/core.host.list/v1/read": ok({ hosts: [makeHost({ modules: [module] })] }) } })
    await menu(user, "shop-db", "Automatic updates")
    const form = await screen.findByRole("dialog", { name: "Automatic updates for shop-db" })
    expect(await within(form).findByText(WAITS)).toBeTruthy()
    await user.keyboard("{Escape}")
    await user.click(await screen.findByRole("button", { name: "shop-db" }))
    const sheet = await screen.findByRole("dialog", { name: "shop-db" })
    expect(within(sheet).getByText(/^Daily from /)).toBeTruthy()
    expect(within(sheet).getByText(WAITS)).toBeTruthy()
  })

  test("with the Docker module on, nothing says that updates wait", async () => {
    const { user } = setup()
    await user.click(await screen.findByRole("button", { name: "shop-db" }))
    const sheet = await screen.findByRole("dialog", { name: "shop-db" })
    expect(within(sheet).getByText(/^Daily from /)).toBeTruthy()
    expect(screen.queryByText(WAITS)).toBeNull()
  })

  test("Turn off leaves both times out", async () => {
    const { user, planned } = setup()
    await menu(user, "shop-db", "Automatic updates")
    await press(user, "Turn off")
    await applyIt(user)
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe("Automatic updates for shop-db are off"))
    expect(planned).toEqual([{ action: "databases.instance.autoupdate", input: { name: "shop-db" } }])
  })
})

describe("removing", () => {
  test("an instance keeps its data volume unless told otherwise, and asks its name", async () => {
    const { user, planned } = setup()
    await menu(user, "analytics", "Remove")
    const form = await screen.findByRole("dialog", { name: "Remove instance analytics" })
    expect((within(form).getByRole("checkbox", { name: "Also delete the data volume" }) as HTMLButtonElement).getAttribute("aria-checked")).toBe("false")
    await press(user, "Review change")
    await user.type(await screen.findByLabelText("Type analytics to confirm"), "analytics")
    await applyIt(user)
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe("analytics removed"))
    expect(planned).toEqual([{ action: "databases.instance.remove", input: { name: "analytics" } }])
  })

  test("with the volume it says what is lost", async () => {
    const { user, planned } = setup()
    await menu(user, "analytics", "Remove")
    await user.click(await screen.findByRole("checkbox", { name: "Also delete the data volume" }))
    expect(screen.getByText("No backup run has dumped this instance.")).toBeTruthy()
    await press(user, "Review change")
    expect(await screen.findByLabelText("Type analytics to confirm")).toBeTruthy()
    expect(planned).toEqual([{ action: "databases.instance.remove", input: { name: "analytics", deleteVolume: true } }])
  })

  test("a kept volume asks for the volume's name", async () => {
    const { user, planned } = setup()
    await press(user, "Delete darkpanel-db-legacy-data")
    await user.type(await screen.findByLabelText("Type darkpanel-db-legacy-data to confirm"), "darkpanel-db-legacy-data")
    await applyIt(user)
    await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe("darkpanel-db-legacy-data deleted"))
    expect(planned).toEqual([{ action: "databases.volume.delete", input: { volume: "darkpanel-db-legacy-data" } }])
  })
})
