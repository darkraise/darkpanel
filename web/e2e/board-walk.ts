import { expect, test, type Locator, type Page } from "@playwright/test"
import { mockApi } from "./fixtures"
import { axeScan, clipped, cutOff, escaping, lostTabs, overprinted, settle, squeezed } from "./page-checks"

// The walk over the state boards of a feature at every viewport and theme of the UI
// profile, and in the narrowest window in which its lists are tables and not cards. Each
// is audited for sideways scroll, cut text and WCAG 2.1 AA, and each of its states is
// saved as <name>-<board>-<state>-<width>-<theme>.png to BOARDS_DIR, or to the
// Playwright results. A long list shows its first 2400 pixels.
const NARROWEST_TABLES = { width: 1082, height: 900 } as const
const VIEWPORTS = [{ width: 1440, height: 900 }, NARROWEST_TABLES, { width: 768, height: 1024 }, { width: 375, height: 812 }] as const
const OUT = process.env.BOARDS_DIR ?? "node_modules/.playwright-results/boards"
const TALLEST = 2400

export interface BoardWalk {
  // The end of the boards' address, which their test ids begin with too.
  name: string
  boards: string[]
  // The time that the pages believe it is.
  now: string
  // The tables that scroll sideways in the narrowest window for tables, as they do on
  // the page that has them.
  scroll?: string[]
  // Brings the states of a board to what no fixture can hold.
  prepare?: (page: Page, states: Locator) => Promise<void>
}

// load opens an address until shown is there. When a network interface of the machine
// comes or goes, as those of containers do, Chromium drops the requests under way, and a
// page that lacks one of its modules stays blank.
export async function load(page: Page, address: string, shown: Locator) {
  await expect(async () => {
    await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}${address}`)
    await expect(shown).toBeVisible({ timeout: 10_000 })
  }).toPass({ timeout: 60_000 })
}

// openBoard shows a board and answers its states.
export async function openBoard(page: Page, { name, now }: Pick<BoardWalk, "name" | "now">, board: string): Promise<Locator> {
  await page.clock.setFixedTime(now)
  await mockApi(page, { signedIn: false })
  const states = page.getByTestId(`${name}-board-${board}`).locator("> section")
  await load(page, `/__boards/${name}?board=${board}`, states.first())
  return states
}

// inEveryView makes a test of each viewport and theme.
export function inEveryView(name: string, view: (page: Page, suffix: string) => Promise<void>) {
  for (const vp of VIEWPORTS) {
    for (const mode of ["light", "dark"] as const) {
      test(`${name} ${vp.width} ${mode}`, async ({ page }) => {
        await page.addInitScript((m) => localStorage.setItem("mode", m), mode)
        await page.setViewportSize(vp)
        await view(page, `${vp.width}-${mode}`)
        await expect(page.locator("html")).toHaveAttribute("data-mode", mode)
      })
    }
  }
}

// audit measures the page as it stands. The tables named in scroll may be wider than
// their frame.
export async function audit(page: Page, scroll: string[] = []) {
  expect.soft(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), "no sideways page scroll").toBe(true)
  expect.soft(await escaping(page), "nothing runs past the viewport outside a scroll box").toEqual([])
  expect.soft((await cutOff(page)).filter((table) => !scroll.some((name) => table.startsWith(`${name}: `))), "no table is wider than its frame").toEqual([])
  expect.soft(await clipped(page), "text stays inside its cell").toEqual([])
  expect.soft(await overprinted(page), "no text runs over the next table cell").toEqual([])
  expect.soft(await squeezed(page), "no table column is squeezed below 12 characters a line").toEqual([])
  expect.soft(await lostTabs(page), "the chosen tab is in sight").toEqual([])
  expect.soft(await axeScan(page), "axe finds no WCAG 2.1 AA violation").toEqual([])
}

export const picture = (name: string) => `${OUT}/${name}.png`

export function walkBoards(walk: BoardWalk) {
  test.describe.configure({ timeout: 240_000 })
  test.use({ timezoneId: "UTC" })
  for (const board of walk.boards) {
    inEveryView(`${walk.name} board ${board}`, async (page, suffix) => {
      const states = await openBoard(page, walk, board)
      await walk.prepare?.(page, states)
      await settle(page)
      await audit(page, page.viewportSize()!.width === NARROWEST_TABLES.width ? walk.scroll : [])
      // The reviews that stand open take the focus, which scrolls the page to one of them,
      // and a clip counts from the top of the page.
      await page.evaluate(() => window.scrollTo(0, 0))
      for (const state of await states.all()) {
        const box = (await state.boundingBox())!
        await page.screenshot({
          path: picture(`${walk.name}-${await state.getAttribute("id")}-${suffix}`),
          fullPage: true,
          clip: { ...box, height: Math.min(box.height, TALLEST) },
          animations: "disabled",
        })
      }
    })
  }
}
