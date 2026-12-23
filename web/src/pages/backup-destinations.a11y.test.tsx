import { screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, test } from "vitest"
import { expectNoAxeViolations } from "@/test/a11y"
import { makeHost, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import * as m12 from "@/modules/m12-fixtures"
import type { BackupDestination } from "@/lib/backup-destinations"
import { BackupDestinationsPage } from "./backup-destinations"

const LIST = "POST /api/v1/actions/backups.destination.list/v1/read"
const HOSTS = "POST /api/v1/actions/core.host.list/v1/read"
const TEST = "POST /api/v1/actions/backups.destination.test/v1/read"
const UPDATE = "POST /api/v1/actions/backups.destination.update/v1/plan"
const DELETE = "POST /api/v1/actions/backups.destination.delete/v1/plan"
const THEMES = ["light", "dark"] as const

// worst is 40 destinations with 48-character names (the longest a name may
// be) and 60-character locations, each used by six hosts.
const worst: BackupDestination[] = Array.from({ length: 40 }, (_, i) => ({
  ...(m12.destinationsDefault[i % 3] as BackupDestination),
  id: `dst-${i}`,
  name: `Destination ${String(i).padStart(2, "0")} ${"x".repeat(34)}`.slice(0, 48),
  location: `s3:https://s3.eu-central-1.amazonaws.com/${"bucket-".repeat(8)}`.slice(0, 60),
  hosts: Array.from({ length: 6 }, (_, h) => `web-${h}`),
}))

const DEFAULT: StubHandler = { body: { output: { destinations: m12.destinationsDefault } } }
const RESTORED: StubHandler = { body: { output: { destinations: m12.destinationsRestored } } }

async function menu(name: string, item?: string) {
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: `Actions for ${name}` }))
  const opened = await screen.findByRole("menu")
  if (item !== undefined) await user.click(within(opened).getByRole("menuitem", { name: item }))
}

// form opens a new destination of kind and, with an error to wait for, sends it empty.
async function form(kind: string, error?: string) {
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Add destination" }))
  await user.click(await screen.findByRole("radio", { name: kind }))
  if (error === undefined) return
  await user.click(screen.getByRole("button", { name: "Review change" }))
  await screen.findByText(error)
}

const STATES: [string, StubHandler, () => Promise<unknown>][] = [
  ["loading", () => new Promise<StubResponse>(() => undefined), () => screen.findByLabelText("Loading the destinations")],
  [
    "error",
    { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the controller is busy", code: "unavailable" } },
    () => screen.findByRole("button", { name: "Retry" }),
  ],
  ["empty", { body: { output: { destinations: [] } } }, () => screen.findByRole("button", { name: "Add destination" })],
  ["default", DEFAULT, () => screen.findByText("Storage box")],
  ["worst case", { body: { output: { destinations: worst } } }, () => screen.findByText(worst[39]!.name)],
  ["hosts to act on", RESTORED, () => screen.findAllByRole("link", { name: "Set up again on web-1" })],
  ["a delete that gives hosts up", RESTORED, async () => {
    await menu("Backblaze archive", "Delete")
    await screen.findByText(/^Darkpanel holds no password for web-1/)
  }],
  ["an S3 form without the key it needs", RESTORED, async () => {
    await menu("Offsite S3", "Edit")
    await userEvent.setup().click(await screen.findByRole("button", { name: "Review change" }))
    await screen.findByText("Darkpanel holds an older key than db-1. Enter the current one, or withhold it below from a host that is to have none.", { selector: ".text-destructive-text" })
  }],
  ["a form that leaves a host out", RESTORED, async () => {
    await menu("Offsite S3", "Edit")
    await userEvent.setup().click(await screen.findByRole("button", { name: "Withhold the credentials from a host" }))
    await screen.findByRole("group", { name: "Withhold the credentials from" })
  }],
  ["an SFTP form whose edit was refused without a new key pair", RESTORED, async () => {
    await menu("Storage box", "Edit")
    await userEvent.setup().click(await screen.findByRole("button", { name: "Review change" }))
    await screen.findByText(m12.newKeyPairRefusal)
  }],
  ["the menu of one in use", DEFAULT, async () => {
    await menu("Offsite S3")
    await screen.findByText(/^Used by /)
  }],
  ["an S3 form", DEFAULT, () => form("S3")],
  ["an S3 form with errors", DEFAULT, () => form("S3", "Enter the bucket.")],
  ["a B2 form", DEFAULT, () => form("B2")],
  ["a B2 form with errors", DEFAULT, () => form("B2", "Enter the bucket.")],
  ["an SFTP form", DEFAULT, () => form("SFTP")],
  ["an SFTP form with errors", DEFAULT, () => form("SFTP", "Paste the server's known_hosts line.")],
  ["the form of a stored SFTP destination", DEFAULT, async () => {
    await menu("Storage box", "Edit")
    await screen.findByRole("button", { name: "Copy public key" })
  }],
  ["a test and its result", DEFAULT, async () => {
    await menu("Offsite S3", "Test")
    await userEvent.setup().click(await screen.findByRole("button", { name: "Test" }))
    await screen.findByText("dial tcp 203.0.113.7:443: connection refused")
  }],
]

afterEach(() => {
  document.documentElement.classList.remove("dark")
})

test.each(THEMES.flatMap((theme) => STATES.map(([name, list, ready]) => [name, theme, list, ready] as const)))(
  "no axe violations in any state: %s, %s",
  async (_name, theme, list, ready) => {
    document.documentElement.classList.toggle("dark", theme === "dark")
    stubFetch({
      [LIST]: list,
      [UPDATE]: { status: 422, body: { type: "about:blank", title: "Invalid input", status: 422, code: "request.invalid_input", detail: "the destination settings are invalid", errors: [{ path: "/newKeyPair", message: m12.newKeyPairRefusal }] } },
      [DELETE]: { body: makePlan("backups.destination.delete", { confirmation: "Backblaze archive" }) },
      [HOSTS]: { body: { output: { hosts: [makeHost()] } } },
      [TEST]: { body: { output: { result: "unreachable", detail: "dial tcp 203.0.113.7:443: connection refused" } } },
    })
    const { container } = renderWithProviders(<BackupDestinationsPage />)
    await ready()
    await expectNoAxeViolations(container)
    for (const above of document.querySelectorAll("[role=dialog], [role=menu]")) await expectNoAxeViolations(above)
  },
  20_000,
)
