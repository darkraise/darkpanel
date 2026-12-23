import { expect, test } from "@playwright/test"
import { mockApi } from "./fixtures"
import { clipped, escaping, settle } from "./page-checks"

// The M12 boards (spec UI-1 to UI-7), screenshotted at 1440x900 in both themes
// as m12-<board>.png and m12-<board>-dark.png to BOARDS_DIR, or to the
// Playwright results. The restore board, which is taller than Chromium can
// photograph on a phone, is taken state by state at every width, as
// <state>-<width>-<theme>.png, and nothing on it may run out of its frame.
const BOARDS = ["destinations", "backups", "databases", "stacks", "docker-updates"]
const OUT = process.env.BOARDS_DIR ?? "node_modules/.playwright-results/boards"
const WIDTHS = [1440, 1082, 768, 375]

const url = (board: string) => `http://127.0.0.1:${process.env.E2E_PORT}/__boards/m12?board=${board}`

for (const mode of ["light", "dark"] as const) {
  test.describe(mode, () => {
    test.beforeEach(async ({ page }) => {
      await mockApi(page, { signedIn: false })
      await page.addInitScript((m) => localStorage.setItem("mode", m), mode)
    })

    for (const board of BOARDS) {
      test(`m12 board ${board} ${mode}`, async ({ page }) => {
        await page.setViewportSize({ width: 1440, height: 900 })
        await page.goto(url(board))
        await expect(page.getByTestId(`m12-board-${board}`)).toBeVisible()
        await expect(page.locator("html")).toHaveAttribute("data-mode", mode)
        const file = mode === "light" ? `m12-${board}.png` : `m12-${board}-dark.png`
        await page.screenshot({ path: `${OUT}/${file}`, fullPage: true, animations: "disabled" })
      })
    }

    for (const width of WIDTHS) {
      test(`m12 board restore ${width} ${mode}`, async ({ page }) => {
        await page.setViewportSize({ width, height: 900 })
        await page.goto(url("restore"))
        const states = page.getByTestId("m12-board-restore").locator("> section")
        await expect(states.first()).toBeVisible()
        await expect(page.locator("html")).toHaveAttribute("data-mode", mode)
        await settle(page)
        expect.soft(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), "no sideways page scroll").toBe(true)
        expect.soft(await escaping(page), "nothing runs past the viewport outside a scroll box").toEqual([])
        expect.soft(await clipped(page), "text stays inside its frame").toEqual([])
        for (const state of await states.all()) {
          await state.screenshot({ path: `${OUT}/${await state.getAttribute("aria-labelledby")}-${width}-${mode}.png`, animations: "disabled" })
        }
      })
    }
  })
}
