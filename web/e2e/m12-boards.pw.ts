import { expect, test } from "@playwright/test"
import { mockApi } from "./fixtures"

// The M12 boards (spec UI-1 to UI-7), screenshotted at 1440x900 in both themes
// as m12-<board>.png and m12-<board>-dark.png to BOARDS_DIR, or to the
// Playwright results.
const BOARDS = ["destinations", "backups", "restore", "databases", "stacks", "docker-updates"]
const OUT = process.env.BOARDS_DIR ?? "node_modules/.playwright-results/boards"

for (const board of BOARDS) {
  for (const mode of ["light", "dark"] as const) {
    test(`m12 board ${board} ${mode}`, async ({ page }) => {
      await mockApi(page, { signedIn: false })
      await page.addInitScript((m) => localStorage.setItem("mode", m), mode)
      await page.setViewportSize({ width: 1440, height: 900 })
      await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}/__boards/m12?board=${board}`)
      await expect(page.getByTestId(`m12-board-${board}`)).toBeVisible()
      await expect(page.locator("html")).toHaveAttribute("data-mode", mode)
      const file = mode === "light" ? `m12-${board}.png` : `m12-${board}-dark.png`
      await page.screenshot({ path: `${OUT}/${file}`, fullPage: true, animations: "disabled" })
    })
  }
}
