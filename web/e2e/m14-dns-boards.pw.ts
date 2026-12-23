import { expect, type Page } from "@playwright/test"
import { dnsNow, domains, refusedUndo } from "../src/modules/cloudflare/dns/fixtures"
import { audit, inEveryView, picture, walkBoards } from "./board-walk"
import { mockApi } from "./fixtures"
import { settle } from "./page-checks"

walkBoards({ name: "m14-dns", boards: ["domains", "zone", "form", "details", "review", "changes"], now: dnsNow })

// A record's change is undone on the page that every change has, so its states are taken
// there and not from a board.
inEveryView("m14-dns undo", async (page, suffix) => {
  await page.clock.setFixedTime(dnsNow)
  const { unhandled } = await mockApi(page, { signedIn: true, dns: true })
  const idOf = (name: string) => domains.default.details.changes.find((c) => c.name === name)!.changeId
  const save = async (state: string) => {
    await settle(page)
    await audit(page)
    await page.screenshot({ path: picture(`m14-dns-undo-${state}-${suffix}`), animations: "disabled" })
  }

  await openChange(page, idOf("old.example.com"))
  await save("offered")
  await page.getByRole("button", { name: "Undo" }).click()
  const dialog = page.getByRole("dialog", { name: "Undo this change?" })
  await expect(dialog).toBeVisible()
  await save("asked")
  await dialog.getByRole("button", { name: "Undo" }).click()
  await expect(page.getByText("Undo started. The change is now reverted.")).toBeVisible()
  await save("done")

  await openChange(page, idOf("relay.example.com"))
  await page.getByRole("button", { name: "Undo" }).click()
  await dialog.getByRole("button", { name: "Undo" }).click()
  await expect(dialog.getByRole("alert")).toHaveText(refusedUndo.later.message)
  await save("refused")

  await openChange(page, idOf("vpn.example.com"))
  await save("lost")
  expect(unhandled).toEqual([])
})

async function openChange(page: Page, id: string) {
  await page.goto(`http://127.0.0.1:${process.env.E2E_PORT}/changes/${id}`)
  await expect(page.getByRole("table", { name: "Effects" })).toBeVisible()
}
