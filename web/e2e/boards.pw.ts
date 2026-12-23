import { expect, test } from "@playwright/test"

const OUT = process.env.BOARDS_DIR ?? "node_modules/.playwright-results/boards"

const BOARDS = [
  { id: "hosts", states: ["Loading", "Error", "Empty", "Mixed fleet", "Worst case"] },
  { id: "host-overview", states: ["Enrolled, online", "Pending", "Revoked", "Offline", "History empty", "History error"] },
  { id: "rollouts", states: ["Loading", "Empty", "Running", "Failed", "Cancelled", "Worst case"] },
] as const

for (const theme of ["light", "dark"] as const) {
  for (const board of BOARDS) {
    test(`board ${board.id} (${theme}) shows every state`, async ({ page }) => {
      await page.setViewportSize({ width: 1440, height: 900 })
      await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}/boards.html?board=${board.id}&theme=${theme}`)
      const root = page.getByTestId(`board-${board.id}`)
      for (const state of board.states) {
        await expect(root.getByRole("heading", { level: 2, name: state })).toBeVisible()
      }
      if (theme === "light") await root.screenshot({ path: `${OUT}/${board.id}.png` })
      else await root.screenshot({ path: `${OUT}/${board.id}-dark.png` })
    })
  }
}

// The v2 boards: the design language and the screens of the UI revamp. Full
// page screenshots go to BOARDS_DIR, or to the Playwright results.
const V2 = { "design-language": "Status", "hosts-v2": "Card grid", "host-overview-v2": "Online", system: "Overview", "docker-install": "Absent" }

for (const [board, first] of Object.entries(V2)) {
  for (const mode of ["light", "dark"] as const) {
    test(`board ${board} ${mode}`, async ({ page }) => {
      await page.setViewportSize({ width: 1440, height: 900 })
      await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}/boards.html?board=${board}&theme=${mode}`)
      await expect(page.getByRole("main")).toBeVisible()
      await expect(page.getByTestId(`board-${board}`).getByRole("heading", { level: 2, name: first, exact: true })).toBeVisible()
      await page.screenshot({ path: `${OUT}/${board}-${mode}.png`, fullPage: true, animations: "disabled" })
    })
  }
}
