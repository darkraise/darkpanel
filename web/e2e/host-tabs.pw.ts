import { expect, test, type Page } from "@playwright/test"
import { HOST_ID, mockApi } from "./fixtures"

const OTHER_HOST_ID = "01JE00000000000000000000H2"

// A host has more tabs than fit most windows. The tab of the open page is in
// sight all the same, on opening the page and after a switch.
const url = (tab: string, host = HOST_ID) => `http://127.0.0.1:${process.env.E2E_PORT}/hosts/${host}/${tab}`

// A page of the app goes to another without a link in the strip.
async function go(page: Page, to: string) {
  await page.evaluate((to) => {
    history.pushState(null, "", to)
    dispatchEvent(new PopStateEvent("popstate"))
  }, to)
}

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
    await go(page, url("firewall"))
    await expectInSight(page, "Firewall")
    await page.getByRole("link", { name: "Overview", exact: true }).click()
    await expectInSight(page, "Overview")
  })

  test(`the open tab is in sight on a host with more of them at ${width} px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 812 })
    const has = (ids: string[]) => ids.map((id) => ({ id, version: 1, enabled: true, available: true, reason: null, checkedAt: "2026-11-11T08:00:00Z" }))
    const more = ["system", "firewall", "docker", "npm", "tailscale", "services", "users", "fail2ban", "console", "jobs", "tuning", "backups", "databases", "stacks"]
    await mockApi(page, {
      signedIn: true, m11: true, m12: true,
      editHost: (h) => ({ ...h, online: true, modules: has(h.id === HOST_ID ? ["tuning"] : more) }),
    })
    await page.goto(url("tuning"))
    await expectInSight(page, "Tuning")
    await go(page, url("tuning", OTHER_HOST_ID))
    await expect(page.getByRole("navigation", { name: "Page sections" }).getByRole("link", { name: "Stacks", exact: true })).toBeAttached()
    await expectInSight(page, "Tuning")
  })
}
