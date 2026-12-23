import { expect, test, type Locator, type Page } from "@playwright/test"
import { load } from "./board-walk"
import { choose, menuOf, ZONE } from "./dns-walk"
import { mockApi } from "./fixtures"

// Changes of DNS records in a browser, where menus and dialogs leave with an animation
// and the focus has to find its way: a record is added by keyboard alone, a guard is
// overridden, a deletion is undone, and a locked record leads to the page that manages it.
test.describe.configure({ timeout: 120_000 })

// open shows the records of example.com. It answers the requests that the mock API has no
// reply for.
async function open(page: Page): Promise<string[]> {
  const { unhandled } = await mockApi(page, { signedIn: true, dns: true })
  await page.setViewportSize({ width: 1440, height: 900 })
  await load(page, ZONE, page.getByRole("table", { name: "DNS records" }))
  return unhandled
}

// tabTo presses Tab until target has the focus, as a keyboard user reaches it.
async function tabTo(page: Page, target: Locator) {
  for (let i = 0; i < 80 && !(await target.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Tab")
  await expect(target).toBeFocused()
}

async function press(page: Page, target: Locator) {
  await expect(target).toBeEnabled()
  await tabTo(page, target)
  await page.keyboard.press("Enter")
}

const rowOf = (page: Page, record: string) => page.getByRole("row").filter({ has: menuOf(page, record) })
const toast = (page: Page, text: string) => page.locator(".dr-toast-title", { hasText: text })
// The cross of a dialog is called Close as well.
const closeOf = (dialog: Locator) => dialog.locator(".dr-overlay-footer").getByRole("button", { name: "Close" })

test("add a record by keyboard", async ({ page }) => {
  const unhandled = await open(page)
  const add = page.getByRole("button", { name: "Add record" })
  await press(page, add)
  const form = page.getByRole("dialog", { name: "Add record" })
  const type = form.getByRole("combobox", { name: "Type" })
  await expect(type).toBeFocused()
  await expect(type).toHaveText("A")
  await page.keyboard.press("Escape")
  await expect(add, "Escape leads back to the button that opened the form").toBeFocused()

  await page.keyboard.press("Enter")
  await expect(type).toBeFocused()
  await tabTo(page, form.getByLabel("Name", { exact: true }))
  await page.keyboard.type("status")
  await expect(form.getByText("Full name: status.example.com")).toBeVisible()
  await press(page, form.getByRole("button", { name: "Use a host's address" }))
  await expect(page.locator("[role=menu]:focus-within")).toBeVisible()
  await expect(page.getByRole("menuitem", { name: "db-1: Offline" })).toHaveAttribute("aria-disabled", "true")
  await page.keyboard.press("ArrowDown")
  await expect(page.getByRole("menuitem", { name: "web-1" })).toBeFocused()
  await page.keyboard.press("Enter")
  const address = form.getByLabel("IPv4 address")
  await expect(address).toHaveValue("203.0.113.7")
  await expect(address, "the field that was filled has the focus").toBeFocused()

  const send = form.getByRole("button", { name: "Review change" })
  await press(page, send)
  const review = page.getByRole("dialog", { name: "Add A record status.example.com" })
  await expect(review.getByLabel("Planned changes")).toContainText("A status.example.com -> 203.0.113.7")
  await page.keyboard.press("Escape")
  await expect(send, "Escape closes one dialog at a time").toBeFocused()
  await page.keyboard.press("Enter")
  await press(page, review.getByRole("button", { name: "Apply" }))
  await expect(review.getByTestId("change-done")).toContainText("completed")
  await expect(review.getByRole("link", { name: "View change" })).toBeVisible()
  await expect(toast(page, "Record added")).toBeVisible()

  await press(page, closeOf(review))
  await expect(page.getByRole("dialog"), "Close also closes the form").toHaveCount(0)
  await expect(add, "the focus is back where the record was asked for").toBeFocused()
  await expect(rowOf(page, "A record status.example.com")).toContainText("203.0.113.7")
  expect(unhandled).toEqual([])
})

test("override a guard", async ({ page }) => {
  const unhandled = await open(page)
  const blog = "A record blog.example.com"
  await expect(rowOf(page, blog)).toContainText("Proxied")
  await choose(page, blog, "Edit")
  const form = page.getByRole("dialog", { name: "Edit blog.example.com" })
  const proxied = form.getByRole("checkbox", { name: "Send traffic through Cloudflare" })
  await proxied.press("Space")
  await expect(proxied).not.toBeChecked()
  await form.getByRole("button", { name: "Review change" }).click()

  const review = page.getByRole("dialog", { name: "Change blog.example.com" })
  await expect(review.getByText("203.0.113.42 becomes public. An undo cannot hide it again.")).toBeVisible()
  await expect(review.getByText("Nginx Proxy Manager on web-1 serves this name.")).toBeVisible()
  const apply = review.getByRole("button", { name: "Apply" })
  await expect(apply).toBeDisabled()
  const override = review.getByRole("checkbox", { name: "Override cloudflare.origin" })
  await override.press("Space")
  await expect(apply).toBeEnabled()
  await expect(override).toBeChecked()
  await expect(override, "the tick keeps the focus while the change is planned again").toBeFocused()
  await apply.click()
  await expect(review.getByTestId("change-done")).toContainText("completed")
  await expect(toast(page, "Record changed")).toBeVisible()

  await closeOf(review).click()
  await expect(menuOf(page, blog), "the focus is back on the menu of the row").toBeFocused()
  await expect(rowOf(page, blog)).toContainText("DNS only")
  expect(unhandled).toEqual([])
})

test("delete and undo", async ({ page }) => {
  const unhandled = await open(page)
  const mail = "A record mail.example.com"
  const review = page.getByRole("dialog", { name: `Delete ${mail}` })
  const undo = page.getByRole("button", { name: "Undo" })
  await choose(page, mail, "Delete")
  await review.getByRole("button", { name: "Apply" }).click()
  await expect(toast(page, "Record deleted")).toBeVisible()
  await review.getByRole("link", { name: "View change" }).click()
  await undo.click()
  await page.getByRole("dialog", { name: "Undo this change?" }).getByRole("button", { name: "Undo" }).click()
  await expect(page.getByText("Undo started. The change is now reverted.")).toBeVisible()
  await page.goBack()
  await expect(menuOf(page, mail), "the row is there again without Refresh").toBeVisible()

  await choose(page, mail, "Delete")
  await review.getByRole("button", { name: "Apply" }).click()
  await expect(review.getByTestId("change-done")).toContainText("completed")
  await closeOf(review).click()
  await expect(page.getByLabel("Find records"), "the focus does not go with the row").toBeFocused()
  await expect(menuOf(page, mail)).toHaveCount(0)
  await page.getByRole("button", { name: "Recent changes" }).click()
  const newest = page.getByRole("dialog", { name: "Recent changes" }).getByRole("row").nth(1)
  await expect(newest).toContainText("Deleted A record")
  await expect(newest, "the first deletion is reverted").toContainText("Completed")
  await newest.getByRole("link", { name: "View change of mail.example.com" }).click()
  await expect(undo).toBeVisible()
  expect(unhandled).toEqual([])
})

test("locked records", async ({ page }) => {
  await open(page)
  const app = "CNAME record app.example.com"
  await tabTo(page, page.getByLabel("Find records"))
  await page.keyboard.type("app.example.com")
  await tabTo(page, page.getByRole("button", { name: `Why the ${app} is locked` }))
  await expect(page.getByRole("tooltip")).toHaveText("app.example.com is a tunnel host name")
  await press(page, menuOf(page, app))
  await expect(page.getByRole("menuitem", { name: "Details" })).toBeFocused()
  for (const name of [/^Edit/, /^Delete/]) {
    const item = page.getByRole("menuitem", { name })
    await expect(item).toHaveAttribute("aria-disabled", "true")
    await expect(item).toContainText("Tunnel host name")
  }
  await page.keyboard.press("ArrowDown")
  await expect(page.getByRole("menuitem", { name: "Open Hostnames" })).toBeFocused()
  await page.keyboard.press("Enter")
  await expect(page).toHaveURL(/\/cloudflare\/hostnames$/)
})
