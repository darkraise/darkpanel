import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"
import type { Host, Session } from "@/api/types"
import { App } from "@/app"
import { adminSession, makePlan, memberSession, renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import type { BackupDestination } from "@/lib/backup-destinations"
import { BackupDestinationsPage } from "./backup-destinations"

afterEach(() => void vi.useRealTimers())

const route = (action: string, op: string) => `POST /api/v1/actions/${action}/v1/${op}`

function host(id: string, name: string): Host {
  return {
    id, name, scope: "admin", isLocal: false, state: "enrolled", online: true, lastSeenAt: "2026-12-12T08:00:00Z", agentVersion: "1.0.0",
    protocolVersion: 1, os: "debian-12", arch: "amd64", supported: true, ingestion: null, modules: [],
  }
}

const hosts = [host("h1", "web-1"), host("h2", "db-2")]

const s3: BackupDestination = {
  id: "d1", name: "Offsite S3", kind: "s3", location: "s3:https://s3.example.com/acme/dp", credentialsVersion: 1, hosts: ["h1", "h2"], outOfDate: [],
  createdAt: "2026-12-01T08:00:00Z",
  s3: { endpoint: "https://s3.example.com", bucket: "acme", prefix: "dp", region: "", accessKeyId: "AKIAEXAMPLE", secretKeyStored: true },
}
const sftp: BackupDestination = {
  id: "d2", name: "Storage box", kind: "sftp", location: "sftp:u1@box.example.com:/backups", credentialsVersion: 1, hosts: [], outOfDate: [],
  createdAt: "2026-12-01T08:00:00Z",
  sftp: { host: "box.example.com", port: 23, user: "u1", basePath: "/backups", knownHosts: "[box.example.com]:23 ssh-ed25519 AAAA", publicKey: "ssh-ed25519 AAAAC3Nz darkpanel" },
}

function stub(destinations: BackupDestination[], extra: Record<string, StubHandler> = {}) {
  return stubFetch({
    [route("backups.destination.list", "read")]: { body: { output: { destinations } } },
    [route("core.host.list", "read")]: { body: { output: { hosts } } },
    ...extra,
  })
}

async function openForm(user: ReturnType<typeof userEvent.setup>, name: string | null) {
  if (name === null) {
    await user.click(await screen.findByRole("button", { name: "Add destination" }))
  } else {
    await user.click(await screen.findByRole("button", { name: `Actions for ${name}` }))
    await user.click(await screen.findByRole("menuitem", { name: "Edit" }))
  }
  return screen.findByRole("dialog")
}

test("kind swaps fields", async () => {
  stub([s3])
  renderWithProviders(<BackupDestinationsPage />)
  const user = userEvent.setup()
  const add = await openForm(user, null)
  const labels = () => within(add).getAllByText((_, el) => el?.tagName === "LABEL").map((l) => l.textContent)
  expect(labels()).toEqual(["Name", "Endpoint", "Bucket", "Prefix (optional)", "Region (optional)", "Access key ID", "Secret access key"])
  await user.click(within(add).getByText("B2"))
  expect(labels()).toEqual(["Name", "Bucket", "Prefix (optional)", "Region", "Key ID", "Application key"])
  await user.click(within(add).getByText("SFTP"))
  expect(labels()).toEqual(["Name", "Host", "Port", "User", "Base path", "Host key line"])
  expect(add.querySelector('input[type="password"]')).toBeNull()
  await user.click(within(add).getByRole("button", { name: "Cancel" }))

  const edit = await openForm(user, "Offsite S3")
  const secret = within(edit).getByLabelText(/Secret access key/) as HTMLInputElement
  expect(secret.value).toBe("")
  expect(within(edit).getByText("Stored")).toBeTruthy()
})

async function fillS3(user: ReturnType<typeof userEvent.setup>, form: HTMLElement) {
  for (const [label, value] of [["Name", "Offsite"], ["Endpoint", "https://s3.example.com"], ["Bucket", "Acme"], ["Access key ID", "AKIAEXAMPLE"], ["Secret access key", "s3cret"]] as const) {
    await user.type(within(form).getByLabelText(label), value)
  }
}

test("a refused destination says why at each field and keeps what was typed", async () => {
  const refusal = { type: "about:blank", title: "Invalid input", status: 422, code: "request.invalid_input", detail: "the destination settings are invalid",
    errors: [{ path: "/s3/bucket", message: "is 3 to 63 lower case letters, digits, dots or hyphens" }, { path: "/name", message: "another destination already has this name" }] }
  stub([s3], { [route("backups.destination.create", "plan")]: { status: 422, body: refusal } })
  renderWithProviders(<BackupDestinationsPage />)
  const user = userEvent.setup()
  const form = await openForm(user, null)
  await fillS3(user, form)
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  expect(await within(form).findByText("Bucket is 3 to 63 lower case letters, digits, dots or hyphens")).toBeTruthy()
  expect(within(form).getByText("another destination already has this name")).toBeTruthy()
  expect(document.activeElement).toBe(within(form).getByLabelText("Name"))
  expect((within(form).getByLabelText("Secret access key") as HTMLInputElement).value).toBe("s3cret")
  await user.type(within(form).getByLabelText("Bucket"), "x")
  expect(within(form).queryByText(/^Bucket is 3 to 63/)).toBeNull()
})

test("closing the review leads back to the form with everything typed", async () => {
  const calls = stub([s3], { [route("backups.destination.create", "plan")]: { body: makePlan("backups.destination.create") } })
  renderWithProviders(<BackupDestinationsPage />)
  const user = userEvent.setup()
  await fillS3(user, await openForm(user, null))
  await user.click(screen.getByRole("button", { name: "Review change" }))
  const review = await screen.findByRole("dialog", { name: "Add the destination Offsite" })
  expect(calls.find((c) => c.path.includes("create/v1/plan"))?.body).toEqual({
    input: { name: "Offsite", kind: "s3", s3: { endpoint: "https://s3.example.com", bucket: "Acme", prefix: "", region: "", accessKeyId: "AKIAEXAMPLE", secretKey: "s3cret" } },
  })
  await user.click(within(review).getAllByRole("button", { name: "Close" })[0]!)
  const form = await screen.findByRole("dialog", { name: "Add a backup destination" })
  expect((within(form).getByLabelText("Secret access key") as HTMLInputElement).value).toBe("s3cret")
})

test("a stored SFTP destination shows its public key with Copy", async () => {
  stub([sftp])
  renderWithProviders(<BackupDestinationsPage />)
  const edit = await openForm(userEvent.setup(), "Storage box")
  expect(within(edit).getByText("Edit destination Storage box")).toBeTruthy()
  expect((within(edit).getByLabelText("Public key") as HTMLInputElement).value).toBe(sftp.sftp!.publicKey)
  expect(within(edit).getByRole("button", { name: "Copy public key" })).toBeTruthy()
})

test.each([
  ["reachable", "Reachable"],
  ["unauthorised", "Unauthorised"],
  ["host_key_mismatch", "Host key mismatch"],
  ["unreachable", "Unreachable"],
])("test results in words: %s", async (result, word) => {
  const calls = stub([s3], { [route("backups.destination.test", "read")]: { body: { output: { result } } } })
  renderWithProviders(<BackupDestinationsPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Actions for Offsite S3" }))
  await user.click(await screen.findByRole("menuitem", { name: "Test" }))
  const dialog = await screen.findByRole("dialog", { name: "Test Offsite S3" })
  expect(within(dialog).getByRole("combobox", { name: "Host" }).textContent).toContain("web-1")
  await user.click(within(dialog).getByRole("button", { name: "Test" }))
  const status = within(dialog).getByRole("status")
  await waitFor(() => expect(status.textContent).toContain(`${word}:`))
  expect(status.textContent).toContain("web-1")
  expect(status.querySelector("svg")).toBeTruthy()
  const sent = calls.find((c) => c.path.includes("backups.destination.test"))
  expect(sent?.body).toEqual({ input: { destination: "d1", hostId: "h1" } })
})

test("delete in use is disabled", async () => {
  stub([s3, sftp], {
    [route("backups.destination.delete", "plan")]: { body: makePlan("backups.destination.delete", { confirmation: "Storage box", diff: [{ op: "-", text: "destination Storage box" }] }) },
  })
  renderWithProviders(<BackupDestinationsPage />)
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Actions for Offsite S3" }))
  const used = await screen.findByRole("menuitem", { name: /Delete/ })
  expect(used.getAttribute("aria-disabled") ?? used.getAttribute("data-disabled")).not.toBeNull()
  expect(within(used).getByText("Used by web-1, db-2")).toBeTruthy()
  await user.keyboard("{Escape}")

  await user.click(screen.getByRole("button", { name: "Actions for Storage box" }))
  await user.click(await screen.findByRole("menuitem", { name: "Delete" }))
  const dialog = await screen.findByRole("dialog", { name: "Delete Storage box" })
  expect(await within(dialog).findByText(/Storage box/, { selector: "code, kbd, strong, b, span" })).toBeTruthy()
})

test("hosts with old credentials are named", async () => {
  stub([{ ...s3, outOfDate: ["h2"] }, { ...s3, id: "d3", name: "Second", outOfDate: ["h1", "h2"] }])
  renderWithProviders(<BackupDestinationsPage />)
  expect(await screen.findByText("Credentials out of date on db-2")).toBeTruthy()
  expect(screen.getByText("Credentials out of date on 2 hosts")).toBeTruthy()
  expect(screen.getByText("Out of date: web-1, db-2")).toBeTruthy()
})

test("the mark goes once the hosts have the new credentials", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let outOfDate = ["h2"]
  stub([], { [route("backups.destination.list", "read")]: () => ({ body: { output: { destinations: [{ ...s3, outOfDate }] } } }) })
  renderWithProviders(<BackupDestinationsPage />)
  expect(await screen.findByText("Credentials out of date on db-2")).toBeTruthy()
  outOfDate = []
  await vi.advanceTimersByTimeAsync(10_000)
  await waitFor(() => expect(screen.queryByText("Credentials out of date on db-2")).toBeNull())
})

test("a repository its host forgot frees the destination without a reload", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let using = ["web-1"]
  stub([], { [route("backups.destination.list", "read")]: () => ({ body: { output: { destinations: [{ ...s3, hosts: using }] } } }) })
  renderWithProviders(<BackupDestinationsPage />)
  expect(await screen.findByRole("cell", { name: "web-1" })).toBeTruthy()
  // The controller notices the forget after the page was opened.
  using = []
  await vi.advanceTimersByTimeAsync(60_000)
  expect(await screen.findByRole("cell", { name: "None" })).toBeTruthy()
  await userEvent.setup({ advanceTimers: vi.advanceTimersByTime }).click(screen.getByRole("button", { name: "Actions for Offsite S3" }))
  const free = await screen.findByRole("menuitem", { name: "Delete" })
  expect(free.getAttribute("aria-disabled") ?? free.getAttribute("data-disabled")).toBeNull()
})

test("a refresh that fails keeps the list and says so", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let down = false
  const refused = { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the controller is busy", code: "unavailable" } }
  stub([], { [route("backups.destination.list", "read")]: () => (down ? refused : { body: { output: { destinations: [s3] } } }) })
  renderWithProviders(<BackupDestinationsPage />)
  const row = await screen.findByRole("button", { name: "Actions for Offsite S3" })
  row.focus()
  down = true
  await vi.advanceTimersByTimeAsync(60_000)
  expect((await screen.findByRole("alert")).textContent).toContain("Couldn't load the backup destinations: the controller is busy")
  expect(document.activeElement).toBe(row)
  down = false
  await vi.advanceTimersByTimeAsync(60_000)
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull())
})

function renderApp(session: Session, path: string) {
  stubFetch({
    "GET /api/v1/auth/session": { body: session },
    "GET /api/v1/controller/listeners": { body: { tailscaleBound: true, message: "Serving on Tailscale." } },
    [route("core.host.list", "read")]: { body: { output: { hosts } } },
    [route("core.update.rollouts", "read")]: { body: { output: { rollouts: [] } } },
    [route("backups.destination.list", "read")]: { body: { output: { destinations: [s3] } } },
  })
  renderWithProviders(<App />, { path, session: null })
}

test("admins only", async () => {
  renderApp(memberSession(), "/settings/backup-destinations")
  expect(await screen.findByText("Only admins can see this page.")).toBeTruthy()
  expect(screen.queryByRole("link", { name: "Backup destinations" })).toBeNull()
})

test("an admin sees the Settings entry and the page", async () => {
  renderApp(adminSession, "/settings/backup-destinations")
  expect(await screen.findByRole("heading", { level: 1, name: "Backup destinations" })).toBeTruthy()
  expect(screen.getAllByRole("link", { name: "Backup destinations" }).length).toBeGreaterThan(0)
  expect(await screen.findByText("Offsite S3")).toBeTruthy()
})
