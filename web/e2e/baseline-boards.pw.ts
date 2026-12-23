import { expect, test } from "@playwright/test"
import { baselineNow } from "../src/modules/baseline-fixtures"
import { openBoard, walkBoards, type BoardWalk } from "./board-walk"

// The boards of the security check.
const WALK: BoardWalk = {
  name: "baseline",
  boards: ["report", "finding", "accept", "fleet"],
  now: baselineNow,
  // No draft holds a day that is typed only in part, just the field of a browser.
  async prepare(page, states) {
    for (const day of await states.filter({ hasText: "a day typed only in part" }).getByLabel("Ends on").all()) {
      await day.pressSequentially("0131")
      await day.blur()
      await page.evaluate(() => window.scrollTo(0, 0))
    }
  },
}

walkBoards(WALK)

test("a day that is typed only in part, or that does not exist, is not taken for no end", async ({ page }) => {
  await openBoard(page, WALK, "accept")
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
