import type { Page } from "@playwright/test"
import { domains } from "../src/modules/cloudflare/dns/fixtures"

// The page of example.com, whose records the walks over the DNS pages change.
export const ZONE = `/cloudflare/dns/${domains.default.details.zone.id}`

// menuOf is the menu button of a record, such as "A record www.example.com".
export const menuOf = (page: Page, record: string) => page.getByRole("button", { name: `Actions for the ${record}`, exact: true })

export async function choose(page: Page, record: string, item: string) {
  await menuOf(page, record).click()
  await page.getByRole("menuitem", { name: item, exact: true }).click()
}
