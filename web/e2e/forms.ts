import type { Page } from "@playwright/test"

// discardForm leaves a filled form by Escape and answers its question.
export async function discardForm(page: Page): Promise<void> {
  await page.keyboard.press("Escape")
  await page.getByRole("button", { name: "Discard changes" }).click()
}

// leave closes what is open by Escape, and discards what was typed if it is asked.
export async function leave(page: Page): Promise<void> {
  await page.keyboard.press("Escape")
  const discard = page.getByRole("button", { name: "Discard changes" })
  if (await discard.isVisible()) await discard.click()
}
