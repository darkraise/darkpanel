import { expect, test, type Page } from "@playwright/test"
import { baselineNow } from "../src/modules/baseline-fixtures"
import { mockApi } from "./fixtures"
import { axeScan, clipped, cutOff, escaping, overprinted, settle, squeezed } from "./page-checks"

// The boards of the security check at every viewport and theme of the UI profile,
// and in the narrowest window in which its lists are tables and not cards. Each is
// audited for sideways scroll, cut text and WCAG 2.1 AA, and each of its states is
// saved as baseline-<board>-<state>-<width>-<theme>.png to BOARDS_DIR, or to the
// Playwright results. A long list shows its first 2400 pixels.
const BOARDS = ["report", "finding", "accept", "fleet"]
const VIEWPORTS = [{ width: 1440, height: 900 }, { width: 1082, height: 900 }, { width: 768, height: 1024 }, { width: 375, height: 812 }] as const
const OUT = process.env.BOARDS_DIR ?? "node_modules/.playwright-results/boards"
const TALLEST = 2400

test.describe.configure({ timeout: 240_000 })
test.use({ timezoneId: "UTC" })

// open shows a board and answers its states.
async function open(page: Page, board: string) {
  await page.clock.setFixedTime(baselineNow)
  await mockApi(page, { signedIn: false })
  await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}/__boards/baseline?board=${board}`)
  const states = page.getByTestId(`baseline-board-${board}`).locator("> section")
  await expect(states.first()).toBeVisible()
  return states
}

// The chosen tabs that their list, which scrolls on a phone, does not show whole.
async function lostTabs(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll("[role=tab][aria-selected=true]")].flatMap((tab) => {
      const [box, list] = [tab, tab.closest("[role=tablist]")!].map((el) => el.getBoundingClientRect())
      return box!.left >= list!.left - 1 && box!.right <= list!.right + 1 ? [] : [tab.textContent]
    }),
  )
}

for (const board of BOARDS) {
  for (const vp of VIEWPORTS) {
    for (const mode of ["light", "dark"] as const) {
      test(`baseline board ${board} ${vp.width} ${mode}`, async ({ page }) => {
        await page.addInitScript((m) => localStorage.setItem("mode", m), mode)
        await page.setViewportSize(vp)
        const states = await open(page, board)
        await expect(page.locator("html")).toHaveAttribute("data-mode", mode)
        // No draft holds a day that is typed only in part, just the field of a browser.
        for (const day of await states.filter({ hasText: "a day typed only in part" }).getByLabel("Ends on").all()) {
          await day.pressSequentially("0131")
          await day.blur()
          await page.evaluate(() => window.scrollTo(0, 0))
        }
        await settle(page)

        expect.soft(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), "no sideways page scroll").toBe(true)
        expect.soft(await escaping(page), "nothing runs past the viewport outside a scroll box").toEqual([])
        expect.soft(await cutOff(page), "no table is wider than its frame").toEqual([])
        expect.soft(await clipped(page), "text stays inside its cell").toEqual([])
        expect.soft(await overprinted(page), "no text runs over the next table cell").toEqual([])
        expect.soft(await squeezed(page), "no table column is squeezed below 12 characters a line").toEqual([])
        expect.soft(await lostTabs(page), "the chosen tab is in sight").toEqual([])
        expect.soft(await axeScan(page), "axe finds no WCAG 2.1 AA violation").toEqual([])

        for (const state of await states.all()) {
          const box = (await state.boundingBox())!
          await page.screenshot({
            path: `${OUT}/baseline-${await state.getAttribute("id")}-${vp.width}-${mode}.png`,
            fullPage: true,
            clip: { ...box, height: Math.min(box.height, TALLEST) },
            animations: "disabled",
          })
        }
      })
    }
  }
}

test("a day that is typed only in part, or that does not exist, is not taken for no end", async ({ page }) => {
  await open(page, "accept")
  const form = page.getByRole("region", { name: "Accept: empty" })
  const day = form.getByLabel("Ends on")
  const note = "Until the end of that day in UTC. Leave empty for no end date."
  const wrong = "Enter a whole date that exists, or leave it empty"

  // Typing starts at the month only where the field did not have the focus.
  const type = async (digits: string) => {
    await form.getByLabel("Reason").fill("Office only")
    await day.pressSequentially(digits)
  }

  await type("0131")
  await expect(day).toHaveAccessibleDescription(note)
  await form.getByRole("button", { name: "Review change" }).click()
  await expect(day).toHaveAccessibleDescription(wrong)
  await expect(day).toHaveAttribute("aria-invalid", "true")

  await type("01312027")
  await expect(day).toHaveValue("2027-01-31")
  await expect(day).toHaveAccessibleDescription(note)
  await type("02302027")
  await expect(day).toHaveValue("")
  await expect(day).toHaveAccessibleDescription(wrong)
})
