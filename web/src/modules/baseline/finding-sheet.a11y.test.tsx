import { screen } from "@testing-library/react"
import { afterEach, describe, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import * as fx from "@/modules/baseline-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import type { Item } from "./baseline"
import { FindingSheet } from "./finding-sheet"
import type { Report } from "./types"

function itemOf(report: Report, id: string): Item {
  const check = report.checks.find((c) => c.id === id)!
  return { check, finding: check.findings[0] }
}

const states: [string, Item, Scope][] = [
  ["a page repairs it", itemOf(fx.reportDefault, "ssh.password"), "admin"],
  ["a page and a command", itemOf(fx.reportReopened, "firewall.off"), "admin"],
  ["accepted", itemOf(fx.reportDefault, "docker.socket-mount"), "admin"],
  ["open again", itemOf(fx.reportReopened, "docker.privileged"), "admin"],
  ["not confirmed", itemOf(fx.reportUnconfirmed, "ports.no-login-service"), "admin"],
  ["a viewer", itemOf(fx.reportMember, "files.root-runs-writable"), "read"],
  ["an unknown check", itemOf(fx.reportUnknown, "ssh.password"), "admin"],
  ["the worst case", itemOf(fx.reportWorst, "accounts.uid0"), "admin"],
]

afterEach(() => document.documentElement.classList.remove("dark"))

describe.each(["light", "dark"])("the sheet in %s", (theme) => {
  test.each(states)("has no axe violation: %s", async (_, item, scope) => {
    document.documentElement.classList.toggle("dark", theme === "dark")
    const nothing = vi.fn()
    renderWithProviders(<FindingSheet item={item} of={fx.reportDefault} covered={false} onClose={nothing} onAccept={nothing} onWithdraw={nothing} />, { hostScope: scope })
    await expectNoAxeViolations(screen.getByRole("dialog"))
  })
})
