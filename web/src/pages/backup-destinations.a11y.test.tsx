import { screen } from "@testing-library/react"
import { afterEach, expect, test } from "vitest"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import * as m12 from "@/modules/m12-fixtures"
import type { BackupDestination } from "@/lib/backup-destinations"
import { BackupDestinationsPage } from "./backup-destinations"

const LIST = "POST /api/v1/actions/backups.destination.list/v1/read"
const HOSTS = "POST /api/v1/actions/core.host.list/v1/read"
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

const STATES: [string, StubHandler, () => Promise<unknown>][] = [
  ["loading", () => new Promise<StubResponse>(() => undefined), () => screen.findByLabelText("Loading the destinations")],
  [
    "error",
    { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the controller is busy", code: "unavailable" } },
    () => screen.findByRole("button", { name: "Retry" }),
  ],
  ["empty", { body: { output: { destinations: [] } } }, () => screen.findByRole("button", { name: "Add destination" })],
  ["default", { body: { output: { destinations: m12.destinationsDefault } } }, () => screen.findByText("Storage box")],
  ["worst case", { body: { output: { destinations: worst } } }, () => screen.findByText(worst[39]!.name)],
]

afterEach(() => {
  document.documentElement.classList.remove("dark")
})

test.each(THEMES.flatMap((theme) => STATES.map(([name, list, ready]) => [name, theme, list, ready] as const)))(
  "no axe violations in any state: %s, %s",
  async (_name, theme, list, ready) => {
    document.documentElement.classList.toggle("dark", theme === "dark")
    stubFetch({ [LIST]: list, [HOSTS]: { body: { output: { hosts: [] } } } })
    const { container } = renderWithProviders(<BackupDestinationsPage />)
    expect(await ready()).toBeTruthy()
    await expectNoAxeViolations(container)
  },
)
