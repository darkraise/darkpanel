import { expect, test } from "@playwright/test"
import { dockerStates, fwRule, fwStatus } from "../src/modules/firewall/fixtures"
import { load, picture } from "./board-walk"
import { HOST_ID, mockApi } from "./fixtures"
import { cutOff, escaping, settle } from "./page-checks"

// A host with container rules, whose long names of bridges and containers must not push
// the buttons of the rules table out of its frame.
const web = { id: "01JD000000000000000000000C", binding: { selector: "customer-forms/customer-forms-web", hostPort: 8080, proto: "tcp" as const }, kind: "allow" as const }
const rules = [
  fwRule({ from: "192.168.100.0/24", toPort: "22", family: "v4", comment: "SSH from the LAN" }),
  fwRule({ id: "01JD0000000000000000000002", direction: "route", from: "192.168.100.250", to: "172.18.100.103", toPort: "8080", outIface: "br-4b1fc0ddf282", family: "v4", comment: `ctr ${web.id}` }),
  fwRule({ id: "01JD0000000000000000000003", from: "2001:db8:1234:5678::/64", toPort: "8000:8100,9000", family: "v6", log: "log-all" }),
  fwRule({ id: "manual-0123456789abcdef", origin: "manual", raw: "allow any 22 0.0.0.0/0 any 0.0.0.0/0 in_eth0 -m owner" }),
]

for (const width of [1440, 1082, 375]) {
  test(`the rules table keeps its buttons in sight at ${width}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await mockApi(page, { signedIn: true })
    await page.route(/\/resources\/firewall\/status$/, (r) => r.fulfill({ json: fwStatus({ rules }) }))
    await page.route(/\/resources\/firewall\/docker$/, (r) => r.fulfill({ json: { ...dockerStates.pinned, rules: [web] } }))
    const table = page.getByRole("table", { name: "Firewall rules" })
    await load(page, `/hosts/${HOST_ID}/firewall`, table)
    await expect(table.getByText("container customer-forms/customer-forms-web")).toBeVisible()
    await settle(page)
    await table.locator("..").screenshot({ path: picture(`firewall-rules-${width}`) })
    expect(await escaping(page)).toEqual([])
    expect(await cutOff(page)).toEqual([])
  })
}
