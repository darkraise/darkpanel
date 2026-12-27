import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test } from "vitest"
import type { DirectoryUser, HostGroup, TailnetDevice } from "@/api/types"
import { expectNoAxeViolations } from "@/test/a11y"
import { makeChange, makePlan, pressBesideDialog, renderWithProviders, stubFetch, type StubResponse } from "@/test/utils"
import { UsersPage } from "./users"

const route = (action: string, op: string) => `POST /api/v1/actions/${action}/v1/${op}`

function dirUser(over: Partial<DirectoryUser>): DirectoryUser {
  return {
    id: `u-${over.username ?? "x"}`, username: "x", role: "member", state: "active", createdAt: "2026-11-20T08:00:00Z", disabled: false,
    grants: [], email: "", tailnetLogin: "", signIn: ["password"], inviteExpiresAt: null, ...over,
  }
}

const groups: HostGroup[] = [
  { id: "g1", name: "web", hostIds: ["h1"], hostCount: 1, grantCount: 1, createdAt: "2026-11-20T08:00:00Z" },
  { id: "g2", name: "db", hostIds: ["h2"], hostCount: 1, grantCount: 1, createdAt: "2026-11-20T08:00:00Z" },
]

const admin = dirUser({ username: "admin", role: "admin" })

function stub(users: () => DirectoryUser[], extra: Parameters<typeof stubFetch>[0] = {}) {
  return stubFetch({
    [route("core.user.directory", "read")]: () => ({ body: { output: { users: users() } } }),
    [route("core.group.list", "read")]: { body: { output: { groups } } },
    ...extra,
  })
}

test("UX-1 invite flow: the form plans core.user.invite, the link shows once, focus returns to the new row", async () => {
  let invited = false
  const noor = dirUser({ username: "noor", state: "pending", signIn: [], grants: [{ role: "operator", target: "g1" }] })
  const calls = stub(() => (invited ? [admin, noor] : [admin]), {
    [route("core.user.invite", "plan")]: { body: makePlan("core.user.invite", { confirmation: null }) },
    [route("core.user.invite", "apply")]: () => {
      invited = true
      return { body: makeChange("core.user.invite", { user: noor, token: "tok-123", expiresAt: "2026-11-26T09:40:00Z" }) }
    },
  })
  renderWithProviders(<UsersPage />)
  const user = userEvent.setup()
  await screen.findByText("admin")
  expect(screen.getByText("darkpanel user delete --username <name>")).toBeTruthy()
  await user.click(screen.getByRole("button", { name: "Invite user" }))
  const form = await screen.findByRole("dialog", { name: "Invite user" })
  await user.type(within(form).getByLabelText("Username"), "noor")
  const roleOnWeb = await within(form).findByRole("radiogroup", { name: "Role on web" })
  expect(within(roleOnWeb).queryAllByRole("radio", { checked: true }), "an unticked group shows no role").toHaveLength(0)
  await user.click(await within(form).findByRole("checkbox", { name: "web" }))
  expect(within(roleOnWeb).getByRole("radio", { name: "Viewer" }).getAttribute("aria-checked")).toBe("true")
  await user.click(within(roleOnWeb).getByRole("radio", { name: "Operator" }))
  await user.type(within(form).getByLabelText("Email (optional)"), "noor@example.com")
  await user.type(within(form).getByLabelText("Tailnet login (optional)"), "noor@github")
  await user.click(within(form).getByRole("button", { name: "Review change" }))

  const change = await screen.findByRole("dialog", { name: "Invite noor" })
  const apply = within(change).getByRole<HTMLButtonElement>("button", { name: "Apply" })
  await waitFor(() => expect(apply.disabled).toBe(false))
  await user.click(apply)
  expect(calls.find((c) => c.path.endsWith("invite/v1/plan"))?.body).toEqual({
    input: { username: "noor", role: "member", grants: [{ role: "operator", target: "g1" }], email: "noor@example.com", tailnetLogin: "noor@github" },
  })

  const link = await screen.findByRole("dialog", { name: "Enrollment link for noor" })
  await pressBesideDialog()
  expect(within(link).getByLabelText("Enrollment link").textContent).toBe(`${window.location.origin}/enroll#tok-123`)
  expect(within(link).getByRole("button", { name: "Copy" })).toBeTruthy()
  expect(within(link).getByText(/^Expires /)).toBeTruthy()
  expect(within(link).getByText(/^http:\/\/localhost(:\d+)? opens only on a computer with an SSH tunnel/)).toBeTruthy()
  await user.click(within(link).getByRole("button", { name: "Done" }))
  await waitFor(() => expect(document.activeElement?.getAttribute("data-username")).toBe("noor"))
  expect(screen.queryByText(/tok-123/)).toBeNull()
})

test("an admin invite sends no grants and hides the access list", async () => {
  const calls = stub(() => [admin], {
    [route("core.user.invite", "plan")]: { body: makePlan("core.user.invite", { confirmation: null }) },
  })
  renderWithProviders(<UsersPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Invite user" }))
  const form = await screen.findByRole("dialog", { name: "Invite user" })
  await user.click(await within(form).findByRole("checkbox", { name: "web" }))
  await user.click(within(form).getByRole("radio", { name: "Admin" }))
  expect(within(form).queryByRole("group", { name: "Access" })).toBeNull()
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  expect(await within(form).findByText("Enter a username")).toBeTruthy()
  await user.type(within(form).getByLabelText("Username"), "ada")
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  await screen.findByRole("dialog", { name: "Invite ada" })
  expect(calls.find((c) => c.path.endsWith("invite/v1/plan"))?.body).toEqual({
    input: { username: "ada", role: "admin", grants: [], email: "", tailnetLogin: "" },
  })
})

test("an email address that is none is told at its field, in an invite and in an edit", async () => {
  const calls = stub(() => [admin, dirUser({ username: "mia" })])
  renderWithProviders(<UsersPage />)
  const user = userEvent.setup()
  const told = (field: HTMLElement) => document.getElementById(field.getAttribute("aria-describedby")!.split(" ")[0]!)?.textContent
  await user.click(await screen.findByRole("button", { name: "Invite user" }))
  const form = await screen.findByRole("dialog", { name: "Invite user" })
  await user.type(within(form).getByLabelText("Username"), "noor")
  const email = within(form).getByLabelText("Email (optional)")
  await user.type(email, "kein-email")
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  await waitFor(() => expect(document.activeElement).toBe(email))
  expect(told(email)).toBe("Enter an email address, such as noor@example.com.")
  await user.click(within(form).getByRole("button", { name: "Cancel" }))

  await user.click(screen.getByRole("button", { name: "Actions for mia" }))
  await user.click(await screen.findByRole("menuitem", { name: "Edit sign-in links" }))
  const edit = await screen.findByRole("dialog", { name: "Edit the sign-in links of mia" })
  await user.type(within(edit).getByLabelText("Email"), "kein-email")
  await user.click(within(edit).getByRole("button", { name: "Review change" }))
  expect(told(within(edit).getByLabelText("Email"))).toBe("Enter an email address, such as noor@example.com.")
  expect(calls.filter((c) => c.path.endsWith("/plan"))).toEqual([])
})

test("UI-1 row menu and access column", async () => {
  stub(() => [
    admin,
    dirUser({ username: "mia", grants: [{ role: "operator", target: "g1" }, { role: "operator", target: "g2" }], signIn: ["password", "oidc"] }),
    dirUser({ username: "sam", grants: [{ role: "viewer", target: "*" }], signIn: ["tailscale"] }),
    dirUser({ username: "noor", state: "pending", signIn: [], inviteExpiresAt: "2099-11-26T09:40:00Z" }),
    dirUser({ username: "kai", state: "pending", signIn: [], inviteExpiresAt: "2026-01-02T09:40:00Z" }),
    dirUser({ username: "lee", state: "pending", signIn: [] }),
    dirUser({ username: "ola", disabled: true }),
  ])
  renderWithProviders(<UsersPage />)
  const user = userEvent.setup()
  const row = async (name: string) => (await screen.findByText(name)).closest("tr") as HTMLElement
  expect(within(await row("mia")).getByText("Operator on web, db")).toBeTruthy()
  expect(within(await row("mia")).getByText("Password and code, OIDC")).toBeTruthy()
  expect(within(await row("sam")).getByText("Viewer on all hosts")).toBeTruthy()
  const day = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" }).format(new Date("2099-11-26T09:40:00Z"))
  expect(within(await row("noor")).getByText(`Invited, expires ${day}`)).toBeTruthy()
  expect(within(await row("kai")).getByText("Invited, link expired")).toBeTruthy()
  expect(within(await row("lee")).getByText("Invited")).toBeTruthy()
  expect(within(await row("noor")).getByText("None yet")).toBeTruthy()
  expect(within(await row("ola")).getByText("Disabled")).toBeTruthy()
  expect(within(await row("admin")).getByText("All hosts")).toBeTruthy()

  const menu = async (name: string) => {
    await user.click(screen.getByRole("button", { name: `Actions for ${name}` }))
    const items = (await screen.findAllByRole("menuitem")).map((i) => i.textContent)
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull())
    return items
  }
  const common = ["Change role", "Edit access", "Edit sign-in links", "Remembered devices"]
  expect(await menu("noor")).toEqual([...common, "New enrollment link", "Cancel invite"])
  expect(await menu("mia")).toEqual([...common, "Disable"])
  expect(await menu("ola")).toEqual([...common, "Enable"])
  // A31: an active user without a password of its own may get a new link.
  expect(await menu("sam")).toEqual([...common, "New enrollment link", "Disable"])
})

test("New enrollment link renews the invite and shows the new link once", async () => {
  const noor = dirUser({ username: "noor", state: "pending", signIn: [] })
  const calls = stub(() => [admin, noor], {
    [route("core.user.renew-invite", "plan")]: { body: makePlan("core.user.renew-invite", { confirmation: null }) },
    [route("core.user.renew-invite", "apply")]: { body: makeChange("core.user.renew-invite", { user: noor, token: "tok-new", expiresAt: "2026-11-27T09:40:00Z" }) },
  })
  renderWithProviders(<UsersPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Actions for noor" }))
  await user.click(await screen.findByRole("menuitem", { name: "New enrollment link" }))
  const change = await screen.findByRole("dialog", { name: "New enrollment link for noor" })
  await user.click(await within(change).findByRole("button", { name: "Apply" }))
  const link = await screen.findByRole("dialog", { name: "Enrollment link for noor" })
  expect(within(link).getByLabelText("Enrollment link").textContent).toBe(`${window.location.origin}/enroll#tok-new`)
  expect(calls.find((c) => c.path.endsWith("renew-invite/v1/plan"))?.body).toEqual({ input: { username: "noor" } })
})

test("Edit access plans core.user.set-grants with the edited grants", async () => {
  const mia = dirUser({ username: "mia", grants: [{ role: "viewer", target: "g2" }] })
  const calls = stub(() => [admin, mia], {
    [route("core.user.set-grants", "plan")]: { body: makePlan("core.user.set-grants", { confirmation: null }) },
  })
  renderWithProviders(<UsersPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Actions for mia" }))
  await user.click(await screen.findByRole("menuitem", { name: "Edit access" }))
  const form = await screen.findByRole("dialog", { name: "Edit the access of mia" })
  await user.click(await within(form).findByRole("checkbox", { name: "All hosts" }))
  await user.click(within(form).getByRole("checkbox", { name: "db" }))
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  await screen.findByRole("dialog", { name: "Edit the access of mia" })
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("set-grants/v1/plan"))?.body).toEqual({ input: { username: "mia", grants: [{ role: "viewer", target: "*" }] } }))
})

test("UX-6: a failed load says so and retries", async () => {
  let fail = true
  stubFetch({
    [route("core.user.directory", "read")]: () =>
      fail ? { status: 500, body: { type: "about:blank", title: "x", status: 500, detail: "boom", code: "internal" } } : { body: { output: { users: [admin] } } },
    [route("core.group.list", "read")]: { body: { output: { groups } } },
  })
  renderWithProviders(<UsersPage />)
  expect(await screen.findByText(/^Couldn't load users/)).toBeTruthy()
  fail = false
  await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }))
  expect(await screen.findByText("admin")).toBeTruthy()
})

const DEVICES = route("core.user.list-tailnet-devices", "read")
const FORGET_PLAN = route("core.user.forget-tailnet-device", "plan")
const FORGET_APPLY = route("core.user.forget-tailnet-device", "apply")
const mia = dirUser({ username: "mia" })
const laptop: TailnetDevice = { stableId: "nL", nodeName: "laptop.tail1234.ts.net", rememberedAt: "2026-10-02T09:00:00Z", lastUsedAt: "2026-11-02T09:30:00Z" }

async function openDevices(name: string) {
  const user = userEvent.setup()
  const trigger = await screen.findByRole("button", { name: `Actions for ${name}` })
  await user.click(trigger)
  await user.click(await screen.findByRole("menuitem", { name: "Remembered devices" }))
  const dialog = await screen.findByRole("dialog", { name: `Remembered devices of ${name}` })
  return { user, trigger, dialog }
}

afterEach(() => {
  document.documentElement.classList.remove("dark")
})

test("A22 UI-3 UX-7 Remembered devices lists the user's devices, and Escape returns focus to the row menu", async () => {
  const calls = stub(() => [admin, mia], { [DEVICES]: { body: { output: { devices: [laptop] } } } })
  renderWithProviders(<UsersPage />)
  const { user, trigger, dialog } = await openDevices("mia")
  expect(await within(dialog).findByText("laptop.tail1234.ts.net")).toBeTruthy()
  expect(within(dialog).getByRole("button", { name: "Forget device laptop" })).toBeTruthy()
  expect(calls.find((c) => c.path.endsWith("core.user.list-tailnet-devices/v1/read"))?.body).toEqual({ input: { username: "mia" } })
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  await waitFor(() => expect(document.activeElement).toBe(trigger))
})

test("UX-7 the row menu's Remembered devices and Forget are reachable by keyboard alone", async () => {
  stub(() => [admin, mia], { [DEVICES]: { body: { output: { devices: [laptop] } } } })
  renderWithProviders(<UsersPage />)
  const user = userEvent.setup()
  const trigger = await screen.findByRole("button", { name: "Actions for mia" })
  for (let i = 0; i < 60 && document.activeElement !== trigger; i++) await user.tab()
  expect(document.activeElement).toBe(trigger)
  await user.keyboard("{Enter}")
  const item = await screen.findByRole("menuitem", { name: "Remembered devices" })
  for (let i = 0; i < 20 && document.activeElement !== item; i++) await user.keyboard("{ArrowDown}")
  expect(document.activeElement).toBe(item)
  await user.keyboard("{Enter}")
  const dialog = await screen.findByRole("dialog", { name: "Remembered devices of mia" })
  const forget = await within(dialog).findByRole("button", { name: "Forget device laptop" })
  for (let i = 0; i < 20 && document.activeElement !== forget; i++) await user.tab()
  expect(document.activeElement).toBe(forget)
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  await waitFor(() => expect(document.activeElement).toBe(trigger))
})

test("UX-5 the devices dialog shows the spinner while it loads", async () => {
  stub(() => [admin, mia], { [DEVICES]: () => new Promise<StubResponse>(() => undefined) })
  renderWithProviders(<UsersPage />)
  const { dialog } = await openDevices("mia")
  expect(await within(dialog).findByLabelText("Loading the devices")).toBeTruthy()
})

test("UX-5 the devices dialog shows a load error with its message", async () => {
  stub(() => [admin, mia], { [DEVICES]: { status: 500, body: { type: "about:blank", title: "internal", status: 500, detail: "server detail for internal", code: "internal" } } })
  renderWithProviders(<UsersPage />)
  const { dialog } = await openDevices("mia")
  expect((await within(dialog).findByRole("alert")).textContent).toBe("server detail for internal")
})

test("UX-5 a user without devices says so in the dialog", async () => {
  stub(() => [admin, mia], { [DEVICES]: { body: { output: { devices: [] } } } })
  renderWithProviders(<UsersPage />)
  const { dialog } = await openDevices("mia")
  expect(await within(dialog).findByText("mia has no remembered devices.")).toBeTruthy()
})

test("A21 forgetting the only device keeps the devices dialog open and focuses its title", async () => {
  let devices = [laptop]
  const calls = stub(() => [admin, mia], {
    [DEVICES]: () => ({ body: { output: { devices } } }),
    [FORGET_PLAN]: { body: makePlan("core.user.forget-tailnet-device", { planId: "p7", confirmation: "nL" }) },
    [FORGET_APPLY]: () => {
      devices = []
      return { body: makeChange("core.user.forget-tailnet-device", laptop) }
    },
  })
  renderWithProviders(<UsersPage />)
  const { user, dialog } = await openDevices("mia")
  await user.click(await within(dialog).findByRole("button", { name: "Forget device laptop" }))
  const change = await screen.findByRole("dialog", { name: "Forget device laptop of mia" })
  await user.type(await within(change).findByLabelText("Type nL to confirm"), "nL")
  await user.click(within(change).getByRole("button", { name: "Forget" }))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Forget device laptop of mia" })).toBeNull())
  const still = screen.getByRole("dialog", { name: "Remembered devices of mia" })
  expect(await within(still).findByText("mia has no remembered devices.")).toBeTruthy()
  const title = within(still).getByRole("heading", { name: "Remembered devices of mia" })
  await waitFor(() => expect(document.activeElement).toBe(title))
  expect(title.getAttribute("tabindex")).toBe("-1")
  expect(calls.find((c) => c.path.endsWith("forget-tailnet-device/v1/plan"))?.body).toEqual({ input: { username: "mia", stableId: "nL" } })
})

test("A21 a Forget started in the devices dialog while focus is still being placed keeps focus in its change dialog", async () => {
  let devices: TailnetDevice[] = [{ ...laptop, stableId: "n1", nodeName: "alpha.ts.net" }, laptop, { ...laptop, stableId: "n3", nodeName: "gamma.ts.net" }]
  let planned = ""
  stub(() => [admin, mia], {
    [DEVICES]: () => ({ body: { output: { devices } } }),
    [FORGET_PLAN]: (call) => {
      planned = (call.body as { input: { stableId: string } }).input.stableId
      return { body: makePlan("core.user.forget-tailnet-device", { planId: "p7", confirmation: planned }) }
    },
    [FORGET_APPLY]: () => {
      devices = devices.filter((d) => d.stableId !== planned)
      return { body: makeChange("core.user.forget-tailnet-device", laptop) }
    },
  })
  renderWithProviders(<UsersPage />)
  const { user, dialog } = await openDevices("mia")
  await user.click(await within(dialog).findByRole("button", { name: "Forget device laptop" }))
  const first = await screen.findByRole("dialog", { name: "Forget device laptop of mia" })
  await user.type(await within(first).findByLabelText("Type nL to confirm"), "nL")
  await user.click(within(first).getByRole("button", { name: "Forget" }))
  const next = await within(dialog).findByRole("button", { name: "Forget device gamma" })
  await waitFor(() => expect(document.activeElement).toBe(next))

  await user.click(next)
  const second = await screen.findByRole("dialog", { name: "Forget device gamma of mia" })
  const field = await within(second).findByLabelText("Type n3 to confirm")
  await user.click(field)
  await new Promise((resolve) => window.setTimeout(resolve, 300))
  expect(document.activeElement).toBe(field)
})

test.each(["light", "dark"] as const)("A23 the open devices dialog has no axe violations in %s", async (theme) => {
  document.documentElement.classList.toggle("dark", theme === "dark")
  stub(() => [admin, mia], { [DEVICES]: { body: { output: { devices: [laptop, { ...laptop, stableId: "nE", nodeName: "" }] } } } })
  renderWithProviders(<UsersPage />)
  const { dialog } = await openDevices("mia")
  await within(dialog).findByText("Unnamed device")
  await expectNoAxeViolations(dialog)
})
