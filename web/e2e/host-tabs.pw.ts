import { expect, test, type Page } from "@playwright/test"
import { HOST_ID, mockApi } from "./fixtures"

// A host has more tabs than fit most windows. The tab of the open page is in
// sight all the same, on opening the page and after a switch.
const url = (tab: string) => `http://127.0.0.1:${process.env.E2E_PORT}/hosts/${HOST_ID}/${tab}`

async function expectInSight(page: Page, name: string) {
  const strip = page.getByRole("navigation", { name: "Page sections" })
  const tab = strip.getByRole("link", { name, exact: true })
  await expect(tab).toHaveAttribute("aria-current", "page")
  const [box, at] = [(await strip.boundingBox())!, (await tab.boundingBox())!]
  expect(at.x, `${name} starts inside the strip`).toBeGreaterThanOrEqual(box.x - 1)
  expect(at.x + at.width, `${name} ends inside the strip`).toBeLessThanOrEqual(box.x + box.width + 1)
}

for (const width of [375, 1440]) {
  test(`the open tab is in sight at ${width} px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 812 })
    await mockApi(page, { signedIn: true, m11: true, m12: true })
    await page.goto(url("tuning"))
    await expectInSight(page, "Tuning")
    // A page of the app goes to another tab without its link in the strip.
    await page.evaluate((to) => {
      history.pushState(null, "", to)
      dispatchEvent(new PopStateEvent("popstate"))
    }, url("firewall"))
    await expectInSight(page, "Firewall")
    await page.getByRole("link", { name: "Overview", exact: true }).click()
    await expectInSight(page, "Overview")
  })
}
