import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, test, vi } from "vitest"
import type { Host, Session } from "@/api/types"
import { App } from "@/app"
import { adminSession, makeChange, makePlan, memberSession, renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import type { BackupDestination } from "@/lib/backup-destinations"
import { newKeyPairRefusal, planRestored, withholdRefusal } from "@/modules/m12-fixtures"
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
  await user.click(within(add).getByRole("button", { name: "Discard changes" }))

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

const plan = route("backups.destination.update", "plan")
const planned = (calls: ReturnType<typeof stub>) => calls.filter((c) => c.path.includes("update/v1/plan")).map((c) => (c.body as { input: unknown }).input)
const invalid = (path: string, message: string) => ({
  status: 422,
  body: { type: "about:blank", title: "Invalid input", status: 422, code: "request.invalid_input", detail: "the destination settings are invalid", errors: [{ path, message }] },
})

describe("an edit that leaves a host out", () => {
  const FOLDED = { name: "Withhold the credentials from a host" }
  const OPEN = { name: "Withhold the credentials from" }

  // edit opens the form of a destination that stands as over says, and what
  // picks its hosts.
  async function edit(over: Partial<BackupDestination>, of = s3, answer: StubHandler = { body: makePlan("backups.destination.update") }) {
    const calls = stub([{ ...of, ...over }], { [plan]: answer })
    renderWithProviders(<BackupDestinationsPage />)
    const user = userEvent.setup()
    const form = await openForm(user, of.name)
    const review = () => user.click(within(form).getByRole("button", { name: "Review change" }))
    return { calls, user, form, review }
  }

  test("offers every host that is sent them or will be, and says what follows", async () => {
    const { calls, user, form, review } = await edit({ hosts: ["app-9", "db-2", "web-1"], credentialsWithheld: ["db-2", "web-1"], cannotForget: ["app-9"], settingUp: ["db-2", "new-1"] })
    expect(within(form).queryByRole("group", OPEN)).toBeNull()
    await user.click(within(form).getByRole("button", FOLDED))
    const group = within(form).getByRole("group", OPEN)
    expect(document.getElementById(group.getAttribute("aria-describedby")!)?.textContent).toBe(
      "A ticked host is sent none, even after an undo, until an admin sets it up here again.",
    )
    const boxes = within(group).getAllByRole("checkbox")
    expect(within(group).getAllByText((_, el) => el?.tagName === "LABEL").map((l) => l.textContent)).toEqual(["app-9", "db-2, being set up", "new-1, being set up"])
    expect(document.activeElement).toBe(boxes[0])
    expect(within(form).queryByRole("button", FOLDED)).toBeNull()
    await user.click(within(group).getByRole("checkbox", { name: "new-1, being set up" }))
    await user.click(within(group).getByRole("checkbox", { name: "app-9" }))
    await review()
    await screen.findByRole("dialog", { name: "Edit Offsite S3" })
    expect(planned(calls)).toEqual([expect.objectContaining({ id: "d1", withhold: ["app-9", "new-1"] })])
  })

  test("sends no such choice unless a host is ticked", async () => {
    const { calls, user, form, review } = await edit({ hosts: ["web-1"] })
    await user.click(within(form).getByRole("button", FOLDED))
    const box = within(form).getByRole("checkbox", { name: "web-1" })
    await user.click(box)
    await user.click(box)
    await review()
    await waitFor(() => expect(planned(calls)).toHaveLength(1))
    expect(Object.keys(planned(calls)[0] as object)).toEqual(["id", "name", "kind", "s3"])
  })

  test("is not asked where nobody would be left out", async () => {
    const { user, form } = await edit({ hosts: ["web-1"], credentialsWithheld: ["web-1"] })
    expect(within(form).queryByRole("button", FOLDED)).toBeNull()
    await user.click(within(form).getByRole("button", { name: "Cancel" }))
    expect(within(await openForm(user, null)).queryByRole("button", FOLDED)).toBeNull()
  })

  test("can be asked for once the plan has named the hosts, and stays in sight after another look at it", async () => {
    const { calls, user, review } = await edit({ hosts: ["db-2", "web-1"] })
    const back = async () => {
      await user.click(within(await screen.findByRole("dialog", { name: "Edit Offsite S3" })).getAllByRole("button", { name: "Close" })[0]!)
      return screen.findByRole("dialog", { name: "Edit destination Offsite S3" })
    }
    await review()
    const again = await back()
    await user.click(within(again).getByRole("button", FOLDED))
    await user.click(within(again).getByRole("checkbox", { name: "db-2" }))
    await user.click(within(again).getByRole("button", { name: "Review change" }))
    const third = await back()
    expect(within(third).getAllByRole("checkbox").map((b) => b.getAttribute("aria-checked"))).toEqual(["true", "false"])
    await waitFor(() => expect(document.activeElement).toBe(within(third).getByRole("button", { name: "Review change" })))
    expect(planned(calls).map((i) => (i as { withhold?: string[] }).withhold)).toEqual([undefined, ["db-2"]])
  })

  test.each([
    ["asks for it", planRestored, true],
    ["names nobody to leave out", [{ op: " ", text: "used by web-1" }], false],
  ])("the plan's dialog says where a host is left out only when the plan %s", async (_what, diff, leads) => {
    const { review } = await edit({}, s3, { body: makePlan("backups.destination.update", { diff }) })
    await review()
    const dialog = await screen.findByRole("dialog", { name: "Edit Offsite S3" })
    expect(within(dialog).queryByText("To leave a host out, close this and withhold the credentials from it in the form.") !== null).toBe(leads)
  })

  test("offers a host whose setup began after the form was opened", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let settingUp: string[] = []
    stub([], { [route("backups.destination.list", "read")]: () => ({ body: { output: { destinations: [{ ...s3, hosts: [], settingUp }] } } }) })
    renderWithProviders(<BackupDestinationsPage />)
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    const form = await openForm(user, "Offsite S3")
    await user.type(within(form).getByLabelText(/^Secret access key/), "s3cret")
    expect(within(form).queryByRole("button", FOLDED)).toBeNull()
    settingUp = ["new-1"]
    await vi.advanceTimersByTimeAsync(60_000)
    await user.click(await within(form).findByRole("button", FOLDED))
    expect(within(form).getByRole("checkbox", { name: "new-1, being set up" })).toBeTruthy()
    expect((within(form).getByLabelText(/^Secret access key/) as HTMLInputElement).value).toBe("s3cret")
  })

  test("a refused host is told at its box", async () => {
    const { calls, user, form, review } = await edit({ hosts: ["app-9", "db-2", "web-1"] }, s3, invalid("/withhold/1", withholdRefusal))
    await user.click(within(form).getByRole("button", FOLDED))
    const box = (name: string) => within(form).getByRole("checkbox", { name })
    await user.click(box("app-9"))
    await user.click(box("web-1"))
    await review()
    const why = await within(form).findByText(`web-1 ${withholdRefusal}`)
    await waitFor(() => expect(document.activeElement).toBe(box("web-1")))
    expect(["app-9", "db-2", "web-1"].map((name) => box(name).getAttribute("aria-invalid"))).toEqual(["false", "false", "true"])
    expect(box("web-1").getAttribute("aria-describedby")).toBe(why.id)
    expect(within(form).queryByRole("alert")).toBeNull()
    await user.click(box("web-1"))
    expect(within(form).queryByText(/is no host/)).toBeNull()
    await review()
    await waitFor(() => expect(planned(calls)).toHaveLength(2))
    expect(planned(calls).map((i) => (i as { withhold: string[] }).withhold)).toEqual([["app-9", "web-1"], ["app-9"]])
  })

  test("a host left out holds no newer credentials that an edit has to bring", async () => {
    const { calls, user, form, review } = await edit({ hosts: ["db-2", "web-1"], newerCredentials: ["db-2", "web-1"] })
    expect(within(form).getByText(/^Darkpanel holds an older key than db-2, web-1\. /)).toBeTruthy()
    await user.click(within(form).getByRole("button", FOLDED))
    await user.click(within(form).getByRole("checkbox", { name: "db-2" }))
    expect(within(form).getByText(/^Darkpanel holds an older key than web-1\. /)).toBeTruthy()
    await review()
    await waitFor(() => expect(document.activeElement).toBe(within(form).getByLabelText("Secret access key")))
    await user.click(within(form).getByRole("checkbox", { name: "web-1" }))
    expect(within(form).queryByText(/older key/)).toBeNull()
    expect(within(form).getByText("Stored")).toBeTruthy()
    await review()
    await waitFor(() => expect(planned(calls)).toHaveLength(1))
    expect(planned(calls)[0]).toMatchObject({ withhold: ["db-2", "web-1"] })
    expect((planned(calls)[0] as { s3: object }).s3).not.toHaveProperty("secretKey")
  })
})

describe("an edit while a host holds newer credentials", () => {
  const b2: BackupDestination = {
    ...s3, id: "d3", name: "Archive", kind: "b2", s3: undefined,
    b2: { bucket: "acme-archive", prefix: "", region: "us-west-004", keyId: "0045f0", applicationKeyStored: true },
  }

  test.each([
    ["S3", s3, "Secret access key", "secretKey"],
    ["B2", b2, "Application key", "applicationKey"],
  ])("asks for the current secret and says why: %s", async (_kind, of, label, key) => {
    const calls = stub([{ ...of, newerCredentials: ["web-1"] }], { [plan]: { body: makePlan("backups.destination.update") } })
    renderWithProviders(<BackupDestinationsPage />)
    const user = userEvent.setup()
    const form = await openForm(user, of.name)
    const why = "Darkpanel holds an older key than web-1. Enter the current one, or withhold it below from a host that is to have none."
    const field = within(form).getByLabelText(label)
    expect(document.getElementById(field.getAttribute("aria-describedby")!)?.textContent).toBe(why)
    expect(within(form).queryByText("Stored")).toBeNull()
    await user.click(within(form).getByRole("button", { name: "Review change" }))
    await waitFor(() => expect(document.activeElement).toBe(field))
    expect(field.getAttribute("aria-invalid")).toBe("true")
    expect(within(form).getByText(why)).toBeTruthy()
    expect(planned(calls)).toEqual([])
    await user.type(field, "current")
    await user.click(within(form).getByRole("button", { name: "Review change" }))
    await waitFor(() => expect(planned(calls)).toHaveLength(1))
    expect(planned(calls)[0]).toMatchObject({ [of.kind]: { [key]: "current" } })
  })

  test("needs a new key pair for SFTP, and the refusal stands at its box", async () => {
    const calls = stub([{ ...sftp, hosts: ["web-1"], newerCredentials: ["web-1"] }], {
      [plan]: (c) =>
        (c.body as { input: { newKeyPair?: boolean } }).input.newKeyPair === true
          ? { body: makePlan("backups.destination.update") }
          : invalid("/newKeyPair", newKeyPairRefusal),
    })
    renderWithProviders(<BackupDestinationsPage />)
    const user = userEvent.setup()
    const form = await openForm(user, "Storage box")
    const box = within(form).getByRole("checkbox", { name: "Make a new key pair" })
    const said = () => document.getElementById(box.getAttribute("aria-describedby")!)?.textContent
    expect(said()).toBe("Needed: Darkpanel holds an older key than web-1. Once saved, the public key is shown: add it to the server at once, or backups fail.")
    await user.click(within(form).getByRole("button", { name: "Review change" }))
    await waitFor(() => expect(said()).toBe(newKeyPairRefusal))
    await waitFor(() => expect(document.activeElement).toBe(box))
    expect(box.getAttribute("aria-invalid")).toBe("true")
    expect(within(form).queryByRole("alert")).toBeNull()
    await user.click(box)
    expect(box.getAttribute("aria-invalid")).toBe("false")
    await user.click(within(form).getByRole("button", { name: "Review change" }))
    await screen.findByRole("dialog", { name: "Edit Storage box" })
    expect(planned(calls).map((i) => (i as { newKeyPair?: boolean }).newKeyPair)).toEqual([undefined, true])
  })

  test("counts the hosts when there are many", async () => {
    const hosts = ["a", "b", "c", "d"]
    stub([{ ...s3, hosts, newerCredentials: hosts }])
    renderWithProviders(<BackupDestinationsPage />)
    const form = await openForm(userEvent.setup(), "Offsite S3")
    expect(within(form).getByText(/^Darkpanel holds an older key than 4 hosts\. /)).toBeTruthy()
  })

  test.each([
    ["has no setup", { credentialsWithheld: ["web-1"] }],
    ["is not enrolled", { cannotForget: ["web-1"] }],
  ])("keeps what is stored when the host that holds them is sent nothing, since it %s", async (_why, over) => {
    stub([{ ...s3, newerCredentials: ["web-1"], ...over }])
    renderWithProviders(<BackupDestinationsPage />)
    const form = await openForm(userEvent.setup(), "Offsite S3")
    expect(within(form).getByText("Stored")).toBeTruthy()
  })
})

test("a new key pair can be made at any time, but not for a destination that has none yet", async () => {
  const calls = stub([sftp], { [route("backups.destination.update", "plan")]: { body: makePlan("backups.destination.update") } })
  renderWithProviders(<BackupDestinationsPage />)
  const user = userEvent.setup()
  const add = await openForm(user, null)
  await user.click(within(add).getByText("SFTP"))
  expect(within(add).queryByRole("checkbox")).toBeNull()
  await user.click(within(add).getByRole("button", { name: "Cancel" }))
  await user.click(within(add).getByRole("button", { name: "Discard changes" }))
  const form = await openForm(user, "Storage box")
  const box = within(form).getByRole("checkbox", { name: "Make a new key pair" })
  expect(document.getElementById(box.getAttribute("aria-describedby")!)?.textContent).toBe("Once saved, the public key is shown: add it to the server at once, or backups fail.")
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  await screen.findByRole("dialog", { name: "Edit Storage box" })
  const { host: server, port, user: account, basePath, knownHosts } = sftp.sftp!
  expect(calls.find((c) => c.path.includes("update/v1/plan"))?.body).toEqual({ input: { id: "d2", name: "Storage box", kind: "sftp", sftp: { host: server, port, user: account, basePath, knownHosts } } })
})

test("a new key pair asked for is not sent along with another kind", async () => {
  const calls = stub([sftp], { [route("backups.destination.update", "plan")]: { body: makePlan("backups.destination.update") } })
  renderWithProviders(<BackupDestinationsPage />)
  const user = userEvent.setup()
  const form = await openForm(user, "Storage box")
  await user.click(within(form).getByRole("checkbox", { name: "Make a new key pair" }))
  await user.click(within(form).getByText("S3"))
  expect(within(form).queryByRole("checkbox")).toBeNull()
  for (const [label, value] of [["Endpoint", "https://s3.example.com"], ["Bucket", "acme"], ["Access key ID", "AKIAEXAMPLE"], ["Secret access key", "s3cret"]] as const) {
    await user.type(within(form).getByLabelText(label), value)
  }
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  await screen.findByRole("dialog", { name: "Edit Storage box" })
  const sent = calls.find((c) => c.path.includes("update/v1/plan"))?.body as { input: object }
  expect(Object.keys(sent.input)).toEqual(["id", "name", "kind", "s3"])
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
  const calls = stub([s3, sftp], {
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
  expect(calls.find((c) => c.path.includes("delete/v1/plan"))?.body).toEqual({ input: { id: "d2" } })
})

describe("deleting a destination its hosts do not free", () => {
  // remove picks Delete of a destination used by db-2 and web-1, standing there
  // as over says, and answers its dialog and the input that was planned.
  async function remove(over: Partial<BackupDestination>) {
    const calls = stub([{ ...s3, hosts: ["db-2", "web-1"], ...over }], {
      [route("backups.destination.delete", "plan")]: { body: makePlan("backups.destination.delete", { confirmation: "Offsite S3" }) },
    })
    renderWithProviders(<BackupDestinationsPage />)
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Actions for Offsite S3" }))
    await user.click(await screen.findByRole("menuitem", { name: "Delete" }))
    const dialog = await screen.findByRole("dialog", { name: "Delete Offsite S3" })
    await within(dialog).findByLabelText("Type Offsite S3 to confirm")
    return { dialog, input: (calls.find((c) => c.path.includes("delete/v1/plan"))?.body as { input: unknown }).input }
  }

  test("gives them up by name and says whose backups only a kit opens", async () => {
    const { dialog, input } = await remove({ cannotForget: ["db-2"], credentialsWithheld: ["web-1"], withoutPassword: ["web-1"] })
    expect(input).toEqual({ id: "d1", giveUp: ["db-2", "web-1"] })
    expect(within(dialog).getByText("Darkpanel holds no password for web-1. Afterwards only its recovery kit opens its backups.")).toBeTruthy()
  })

  test("names every host without a held password", async () => {
    const { dialog } = await remove({ credentialsWithheld: ["db-2", "web-1"], withoutPassword: ["db-2", "web-1"] })
    expect(within(dialog).getByText("Darkpanel holds no password for db-2, web-1. Afterwards only their recovery kits open their backups.")).toBeTruthy()
  })

  test("leaves the held passwords to the plan, which names their hosts", async () => {
    const { dialog, input } = await remove({ cannotForget: ["db-2", "web-1"] })
    expect(input).toEqual({ id: "d1", giveUp: ["db-2", "web-1"] })
    expect(within(dialog).queryByText(/recovery kit/)).toBeNull()
  })

  test("waits for the host that has to forget its repository, and names only that one", async () => {
    stub([{ ...s3, hosts: ["db-2", "web-1"], cannotForget: ["db-2"] }])
    renderWithProviders(<BackupDestinationsPage />)
    await userEvent.setup().click(await screen.findByRole("button", { name: "Actions for Offsite S3" }))
    const item = await screen.findByRole("menuitem", { name: /Delete/ })
    expect(item.getAttribute("aria-disabled") ?? item.getAttribute("data-disabled")).not.toBeNull()
    expect(within(item).getByText("Used by web-1")).toBeTruthy()
  })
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

describe("how the hosts stand", () => {
  // told are the lines the row of Offsite S3 has under the hosts using it.
  async function told(over: Partial<BackupDestination>, kind: BackupDestination = s3) {
    stub([{ ...kind, name: "Offsite S3", hosts: ["db-2", "web-1"], ...over }])
    renderWithProviders(<BackupDestinationsPage />)
    const row = (await screen.findByRole("cell", { name: "Offsite S3" })).closest("tr")!
    // The links need the hosts' ids, which another read answers.
    await waitFor(() => expect(within(row).queryByText(/h[12]/)).toBeNull())
    return row
  }
  const lines = (row: HTMLElement) => within(row).queryAllByRole("listitem").map((l) => l.textContent)

  test("one that is sent no credentials is named, with the place where it is set up again", async () => {
    const row = await told({ credentialsWithheld: ["web-1"] })
    expect(await within(row).findByText("No new credentials for web-1")).toBeTruthy()
    const again = await within(row).findByRole("link", { name: "Set up again on web-1" })
    expect([again.textContent, again.getAttribute("href")]).toEqual(["Set up again", "/hosts/h1/backups"])
    await userEvent.setup().click(within(row).getByRole("button", { name: "About: No new credentials for web-1" }))
    expect((await screen.findAllByText(/Revoke a host you do not know/)).length).toBeGreaterThan(0)
  })

  test.each([
    ["No new credentials for 2 hosts", "Set up again", { credentialsWithheld: ["db-2", "web-1"] }],
    ["Repositories of 2 hosts are elsewhere", "Compare the location", { elsewhere: ["db-2", "web-1"] }],
  ])("several are named one by one, each with its own link: %s", async (label, what, over) => {
    const row = await told(over)
    expect(await within(row).findByText(label)).toBeTruthy()
    await within(row).findByRole("link", { name: `${what} on db-2` })
    expect(within(row).getAllByRole("link").map((l) => [l.textContent, l.getAttribute("href")])).toEqual([["db-2", "/hosts/h2/backups"], ["web-1", "/hosts/h1/backups"]])
  })

  test("several with newer credentials are named beside the one edit they need", async () => {
    const row = await told({ newerCredentials: ["db-2", "web-1"] })
    expect(await within(row).findByText("Newer credentials on 2 hosts")).toBeTruthy()
    expect(within(row).getByText("Newer: db-2, web-1")).toBeTruthy()
  })

  test("one whose repository lies elsewhere is named, with the place that shows where", async () => {
    const row = await told({ elsewhere: ["db-2"] })
    expect(await within(row).findByText("Repository of db-2 is elsewhere")).toBeTruthy()
    const compare = await within(row).findByRole("link", { name: "Compare the location on db-2" })
    expect([compare.textContent, compare.getAttribute("href")]).toEqual(["Compare the location", "/hosts/h2/backups"])
  })

  test.each([
    ["S3", s3, "Enter the current key"],
    ["SFTP", sftp, "Make a new key pair"],
  ])("newer credentials than the controller's ask for an edit: %s", async (_kind, of, way) => {
    const row = await told({ newerCredentials: ["web-1"] }, of)
    expect(await within(row).findByText("Newer credentials on web-1")).toBeTruthy()
    const edit = within(row).getByRole("button", { name: `${way} of Offsite S3` })
    expect(edit.textContent).toBe(way)
    const user = userEvent.setup()
    await user.click(edit)
    await screen.findByRole("dialog", { name: "Edit destination Offsite S3" })
    await user.keyboard("{Escape}")
    await waitFor(() => expect(document.activeElement).toBe(edit))
  })

  test("each host is told once, by what comes first, the worst on top", async () => {
    const all = ["a", "b", "c", "d"]
    const row = await told({ hosts: all, outOfDate: ["b", "d"], newerCredentials: ["a", "c"], credentialsWithheld: ["a", "b"], withoutPassword: ["a", "b"], elsewhere: ["a"] })
    expect(lines(row)).toEqual([
      expect.stringMatching(/^Repository of a is elsewhere/),
      expect.stringMatching(/^No new credentials for b/),
      expect.stringMatching(/^Newer credentials on c/),
      expect.stringMatching(/^Credentials out of date on d/),
    ])
  })

  test.each([
    ["out of date", { outOfDate: ["db-2"] }],
    ["without a setup", { credentialsWithheld: ["db-2"], withoutPassword: ["db-2"] }],
    ["elsewhere", { elsewhere: ["db-2"] }],
    ["with newer credentials", { newerCredentials: ["db-2"] }],
  ])("nothing is asked for a host that is not enrolled: %s", async (_state, over) => {
    expect(lines(await told({ hosts: ["db-2"], cannotForget: ["db-2"], ...over }))).toEqual([])
  })

  test("a host that is behind may have to wait for an edit, as after a restore of Darkpanel", async () => {
    const row = await told({ outOfDate: ["db-2"] })
    await userEvent.setup().click(within(row).getByRole("button", { name: "About: Credentials out of date on db-2" }))
    expect((await screen.findAllByText("Darkpanel sends the new ones as soon as it reaches the host. After it was restored from a backup, it first waits for an edit.")).length).toBeGreaterThan(0)
  })
})

test.each([
  ["is sent none", { credentialsWithheld: ["h2"] }],
  ["is not enrolled", { cannotForget: ["h2"] }],
  ["has its repository elsewhere", { elsewhere: ["h2"] }],
])("the list is not read in haste for a host that %s", async (_why, over) => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  const calls = stub([{ ...s3, outOfDate: ["h2"], ...over }])
  renderWithProviders(<BackupDestinationsPage />)
  await screen.findByRole("cell", { name: "Offsite S3" })
  const listed = () => calls.filter((c) => c.path.includes("backups.destination.list")).length
  await vi.advanceTimersByTimeAsync(50_000)
  expect(listed()).toBe(1)
  await vi.advanceTimersByTimeAsync(10_000)
  await waitFor(() => expect(listed()).toBe(2))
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

test("a destination that goes hands the focus on its menu over to the page", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  let destinations = [s3, sftp]
  stub([], { [route("backups.destination.list", "read")]: () => ({ body: { output: { destinations } } }) })
  renderWithProviders(<BackupDestinationsPage />)
  ;(await screen.findByRole("button", { name: "Actions for Storage box" })).focus()
  destinations = [s3]
  await vi.advanceTimersByTimeAsync(60_000)
  await waitFor(() => expect(screen.queryByText("Storage box")).toBeNull())
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("heading", { level: 1 })))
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

test("a new SFTP destination ends with the key that its server needs, and its place names the port", async () => {
  const made = (of: object) => makeChange("backups.destination.create", of)
  stub([sftp], {
    [route("backups.destination.create", "plan")]: { body: makePlan("backups.destination.create") },
    [route("backups.destination.create", "apply")]: { body: made(sftp) },
    "GET /api/v1/changes/c1": { body: made(sftp) },
  })
  renderWithProviders(<BackupDestinationsPage />)
  const user = userEvent.setup()
  expect(await screen.findByText("Port 23")).toBeTruthy()
  const form = await openForm(user, null)
  await user.click(within(form).getByText("SFTP"))
  for (const [label, value] of [["Name", "Storage box"], ["Host", "box.example.com"], ["User", "u1"], ["Base path", "/backups"], ["Host key line", "box.example.com ssh-ed25519 AAAA"]] as const) {
    await user.type(within(form).getByLabelText(label), value)
  }
  await user.click(within(form).getByRole("button", { name: "Review change" }))
  await user.click(await screen.findByRole("button", { name: "Apply" }))
  const dialog = await screen.findByRole("dialog", { name: "Add this key for Storage box" })
  expect(within(dialog).getByText(/^Append it to authorized_keys of u1 on box\.example\.com\./)).toBeTruthy()
  expect(within(dialog).getByLabelText<HTMLInputElement>("Public key").value).toBe(sftp.sftp!.publicKey)
  await user.click(within(dialog).getByRole("button", { name: "Done" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
}, 20_000)
