import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import { HOST_ID, mockApi } from "./fixtures"
import { escaping } from "./page-checks"
import * as m12 from "../src/modules/m12-fixtures"

// The Stacks tab (spec UI-6, UX-1, UX-7, UX-9) by keyboard alone: a stack that
// is behind deployed and checked, one refused by the policy and then trusted
// with the code, one added up to its first deploy, one given other secrets and
// a new key, one edited and one deleted; and no sideways scroll at each
// viewport.
const TAB = () => `http://127.0.0.1:${process.env.E2E_PORT}/hosts/${HOST_ID}/stacks`
const VIEWPORTS = [
  { width: 375, height: 812 },
  { width: 768, height: 1024 },
  { width: 1440, height: 900 },
]
const HEAD = m12.stackDetail.head
const SHORT = HEAD.slice(0, 7)
const PLANNED = [
  { op: "+", text: `commit ${m12.stackDetail.deployed.slice(0, 7)} → ${SHORT}: 4 commits` },
  ...m12.stackDetail.commits.map((c) => ({ op: " ", text: `${c.hash.slice(0, 7)} ${c.subject}` })),
  { op: "+", text: "service api: configuration changed (healthcheck, volumes)" },
  { op: "+", text: "service redis: image changed" },
]

const STEP_UP = ["stacks.stack.trust", "stacks.stack.set-secrets", "stacks.stack.rotate-key"]

const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })
const actionOf = (route: Route) => /actions\/([^/]+)/.exec(route.request().url())![1]!

// tabTo presses Tab until target has focus, as a keyboard user reaches it.
async function tabTo(page: Page, target: Locator) {
  for (let i = 0; i < 80; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return
    await page.keyboard.press("Tab")
  }
  await expect(target).toBeFocused()
}

async function press(page: Page, target: Locator) {
  await expect(target).toBeEnabled()
  await tabTo(page, target)
  await page.keyboard.press("Enter")
}

// open shows the tab with the stack shop, four commits behind.
async function open(page: Page, scope: true | "operate" | "read" = true) {
  const seen = {
    planned: [] as { action: string; input: Record<string, unknown> }[],
    confirmations: [] as unknown[],
    elevated: false,
    // Whether the policy refuses a deploy's plan.
    refused: false,
    state: "completed",
    stack: { ...m12.stackDetail } as Partial<typeof m12.stackDetail> | null,
    // How the fetches end, in turn.
    fetches: [] as string[],
  }
  await mockApi(page, { signedIn: true, m12: scope })
  await page.route(/\/api\/v1\/events$/, (route) => route.fulfill({ status: 200, contentType: "text/event-stream", body: `retry: 200\nevent: change\ndata: ${JSON.stringify({ changeId: "change-stacks.stack.deploy", action: "stacks.stack.deploy", state: "completed" })}\n\n` }))
  await page.route(/\/actions\/stacks\.stack\.list\/v1\/read$/, (route) => json(route, { output: { stacks: seen.stack === null ? [] : [seen.stack] } }))
  await page.route(/\/actions\/stacks\.stack\.get\/v1\/read$/, (route) => {
    const { name } = (route.request().postDataJSON() as { input: { name: string } }).input
    return json(route, { output: name === "blog" ? { ...m12.stackDetail, name, deployed: "", head: "", behind: null, commits: [], deploys: [], envNames: [], auto: null } : seen.stack })
  })
  await page.route(/\/actions\/stacks\.stack\.fetch\/v1\/read$/, (route) => {
    const result = seen.fetches.shift()!
    return json(route, { output: { name: "blog", deployed: "", head: result === "ok" ? HEAD : "", commits: [], fetchedAt: m12.m12Now, result } })
  })
  await page.route(/\/actions\/stacks\.[^/]+\/v1\/plan$/, (route) => {
    const action = actionOf(route)
    if (STEP_UP.includes(action) && !seen.elevated) return json(route, { type: "about:blank", title: "Step-up required", status: 403, detail: "Enter a fresh authenticator code", code: "auth.step_up_required" }, 403)
    const { input } = route.request().postDataJSON() as { input: Record<string, unknown> }
    seen.planned.push({ action, input })
    if (seen.refused && action === "stacks.stack.deploy") return json(route, { type: "about:blank", title: "Refused", status: 422, detail: "the untrusted stack policy refuses compose.yaml", ...m12.restrictedRefusal }, 422)
    const deletes = action === "stacks.stack.delete"
    return json(route, { planId: `plan-${action}`, hostId: HOST_ID, action, version: 1, inputHash: "sha256:fixture", diff: action === "stacks.stack.deploy" ? PLANNED : [{ op: deletes ? "-" : "+", text: action }], guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: deletes ? input.name : null })
  })
  const changeOf = (action: string) => ({ id: `change-${action}`, hostId: HOST_ID, action, version: 1, class: "compensable", state: seen.state, actor: "user:admin", createdAt: m12.m12Now, updatedAt: m12.m12Now, revertDeadline: null, output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null })
  await page.route(/\/actions\/stacks\.[^/]+\/v1\/apply$/, (route) => {
    seen.confirmations.push((route.request().postDataJSON() as { confirmation?: string }).confirmation)
    return json(route, changeOf(actionOf(route)), 202)
  })
  await page.route(/\/api\/v1\/changes\/change-stacks\.[^/]+$/, (route) => json(route, changeOf(/change-(.*)$/.exec(route.request().url())![1]!)))
  await page.route(/\/api\/v1\/auth\/step-up$/, (route) => {
    seen.elevated = true
    return json(route, { elevatedUntil: "2099-01-01T00:00:00Z" })
  })
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(TAB())
  await expect(page.getByRole("table", { name: "Stacks" })).toBeVisible()
  return seen
}

const theSheet = (page: Page) => page.getByRole("dialog", { name: "shop", exact: true })
const theName = (page: Page) => page.getByRole("button", { name: "shop", exact: true })
const theToast = (page: Page, title: string) => page.locator(".dr-toast-title", { hasText: title })

test("deploy a stack that is behind by keyboard", async ({ page }) => {
  const seen = await open(page, "operate")
  await press(page, theName(page))
  const sheet = theSheet(page)
  await expect(sheet.getByText("Commits behind: 4 behind")).toBeVisible()
  const deploy = sheet.getByRole("button", { name: "Deploy", exact: true })
  await press(page, deploy)
  const change = page.getByRole("dialog", { name: `Deploy shop at ${SHORT}` })
  for (const { text } of PLANNED) await expect(change.getByLabel("Planned changes")).toContainText(text)
  seen.state = "applying"
  await press(page, change.getByRole("button", { name: "Apply" }))
  await expect(change.getByText("Deploying: waits up to 2 min for health")).toBeVisible()
  seen.stack = { ...m12.stackDetail, deployed: HEAD, behind: 0, commits: [], auto: null }
  seen.state = "completed"
  await expect(change.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(change).toBeHidden()
  await expect(sheet, "Escape closes the change dialog and not the sheet under it").toBeVisible()
  await expect(deploy, "the focus is back in the sheet").toBeFocused()
  await expect(sheet.getByText("Commits behind: Up to date")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(sheet).toBeHidden()
  await expect(theName(page)).toBeFocused()
  await expect(page.getByRole("row", { name: /^shop/ })).toContainText("Up to date")
  expect(seen.planned).toEqual([{ action: "stacks.stack.deploy", input: { name: "shop", commit: HEAD } }])
})

test("a deploy whose dialog was closed is told in the sheet and in the row", async ({ page }) => {
  const seen = await open(page, "operate")
  await press(page, theName(page))
  const sheet = theSheet(page)
  await expect(sheet.getByText("Repository access")).toBeVisible()
  const progress = sheet.getByRole("status", { name: "Deploy progress" })
  await expect(progress, "a screen reader knows the region before it has text").toHaveCount(1)
  await expect(progress).toBeEmpty()
  await press(page, sheet.getByRole("button", { name: "Deploy", exact: true }))
  const change = page.getByRole("dialog", { name: `Deploy shop at ${SHORT}` })
  seen.state = "applying"
  await press(page, change.getByRole("button", { name: "Apply" }))
  await expect(change.getByText("Deploying: waits up to 2 min for health")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(change).toBeHidden()
  await expect(progress).toHaveText("Deploying")
  await page.keyboard.press("Escape")
  await expect(sheet).toBeHidden()
  const deploying = page.getByRole("row", { name: /^shop/ }).getByRole("status").filter({ hasText: "Deploying" })
  await expect(deploying).toBeVisible()
  seen.state = "completed"
  await expect(theToast(page, `shop runs ${SHORT}`)).toBeVisible()
  await expect(deploying).toHaveCount(0)
})

test("a check keeps the focus on its button", async ({ page }) => {
  await open(page, "operate")
  let checks = 0
  let end = () => {}
  await page.route(/\/actions\/stacks\.stack\.fetch\/v1\/read$/, async (route) => {
    checks++
    await new Promise<void>((resolve) => (end = resolve))
    await json(route, { output: { name: "shop", deployed: m12.stackDetail.deployed, head: HEAD, commits: m12.stackDetail.commits, fetchedAt: m12.m12Now, result: "ok" } })
  })
  await press(page, theName(page))
  const check = theSheet(page).getByRole("button", { name: "Check now" })
  await press(page, check)
  await expect(check).toHaveAttribute("aria-busy", "true")
  await expect(check, "while the check runs").toBeFocused()
  await page.keyboard.press("Enter")
  end()
  await expect(theToast(page, "shop checked")).toBeVisible()
  await expect(check, "after the check").toBeFocused()
  await expect(check).not.toHaveAttribute("aria-busy", "true")
  expect(checks, "a second Enter starts no second check").toBe(1)
})

test("a refused deploy names the keys, and trusting asks for the code", async ({ page }) => {
  const seen = await open(page)
  seen.refused = true
  await press(page, theName(page))
  const sheet = theSheet(page)
  const deploy = sheet.getByRole("button", { name: "Deploy", exact: true })
  await press(page, deploy)
  const change = page.getByRole("dialog", { name: `Deploy shop at ${SHORT}` })
  await expect(change.getByRole("table", { name: "Refused keys" }).getByRole("row")).toHaveCount(5)
  await expect(change.getByRole("button", { name: "Apply" })).toBeDisabled()
  await page.keyboard.press("Escape")
  await expect(deploy).toBeFocused()

  await press(page, sheet.getByRole("button", { name: "Trust", exact: true }))
  const trust = page.getByRole("dialog", { name: "Trust stack shop" })
  await press(page, trust.getByRole("button", { name: "Review change" }))
  await expect(page.getByLabel("Authenticator code", { exact: true })).toBeFocused()
  await page.keyboard.type("123456")
  await page.keyboard.press("Enter")
  const apply = trust.getByRole("button", { name: "Apply" })
  await expect(apply).toBeEnabled()
  seen.stack = { ...m12.stackDetail, trusted: true }
  await press(page, apply)
  await expect(trust.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(trust).toBeHidden()
  await expect(sheet.getByText("Trusted with root")).toBeVisible()
  await expect(sheet.getByRole("button", { name: "Untrust" })).toBeVisible()
  await expect(sheet.getByRole("heading", { name: "shop", exact: true }), "the button that had the focus is gone").toBeFocused()
  expect(seen.planned.map((p) => p.action)).toEqual(["stacks.stack.deploy", "stacks.stack.trust"])
})

async function enterCode(page: Page) {
  await expect(page.getByLabel("Authenticator code", { exact: true })).toBeFocused()
  await page.keyboard.type("123456")
  await page.keyboard.press("Enter")
}

test("add an SSH stack through its secrets, its key and its first deploy by keyboard", async ({ page }) => {
  const seen = await open(page)
  seen.fetches = ["auth_failed", "ok"]
  await press(page, page.getByRole("button", { name: "Add stack" }))
  const form = page.getByRole("dialog", { name: "Add a stack on web-1" })
  await expect(form.getByLabel("Name", { exact: true })).toBeFocused()
  await page.keyboard.type("blog")
  await page.keyboard.press("Tab")
  await page.keyboard.type("git@github.com:acme/blog.git")
  await expect(form.getByLabel("Sign-in")).toHaveText("Deploy key (SSH)")
  await press(page, form.getByRole("button", { name: "Review change" }))
  await press(page, page.getByRole("dialog", { name: "Add stack blog" }).getByRole("button", { name: "Apply" }))

  const secrets = page.getByRole("dialog", { name: "Stack secrets" })
  await expect(secrets.getByLabel("Variable 1 name")).toBeFocused()
  await page.keyboard.type("DATABASE_URL")
  await page.keyboard.press("Tab")
  await page.keyboard.type("postgresql://blog")
  await press(page, secrets.getByRole("button", { name: "Review change" }))
  await enterCode(page)
  await press(page, page.getByRole("dialog", { name: "Save the secrets of blog" }).getByRole("button", { name: "Apply" }))

  const access = page.getByRole("dialog", { name: "Add this deploy key to the Git host" })
  const key = access.getByLabel("Deploy key", { exact: true })
  await expect(key).toHaveValue(m12.deployKey.publicKey)
  await press(page, access.getByRole("button", { name: "Check now" }))
  await expect(access.getByRole("alert")).toContainText("github.com did not accept the key yet.")
  await expect(access.getByRole("button", { name: "Try again" }), "the button keeps the focus while it fetches").toBeFocused()
  await page.keyboard.press("Enter")

  const deploy = page.getByRole("dialog", { name: `Deploy blog at ${SHORT}` })
  await press(page, deploy.getByRole("button", { name: "Apply" }))
  await expect(deploy.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(page.getByRole("button", { name: "Add stack" }), "the button that started the flow has the focus again").toBeFocused()
  expect(seen.planned).toEqual([
    { action: "stacks.stack.create", input: { name: "blog", repository: "git@github.com:acme/blog.git", branch: "main", composeFiles: ["compose.yaml"], auth: "key", pollMinutes: 15, healthWaitMinutes: 3 } },
    { action: "stacks.stack.set-secrets", input: { name: "blog", env: { DATABASE_URL: "postgresql://blog" } } },
    { action: "stacks.stack.deploy", input: { name: "blog", commit: HEAD } },
  ])
})

test("change the secrets of a stack and make it a new key by keyboard", async ({ page }) => {
  const seen = await open(page)
  await press(page, theName(page))
  const sheet = theSheet(page)
  const edit = sheet.getByRole("button", { name: "Edit secrets" })
  await press(page, edit)
  const secrets = page.getByRole("dialog", { name: "Edit secrets of shop" })
  await expect(secrets.getByLabel("New value of DATABASE_URL")).toBeFocused()
  await page.keyboard.type("postgresql://new")
  await press(page, secrets.getByRole("button", { name: "Remove SMTP_PASSWORD" }))
  await expect(secrets.getByRole("button", { name: "Keep SMTP_PASSWORD" })).toBeFocused()
  await press(page, secrets.getByRole("button", { name: "Add value" }))
  await expect(secrets.getByLabel("Variable 2 name")).toBeFocused()
  await press(page, secrets.getByRole("button", { name: "Remove variable 2" }))
  await expect(secrets.getByRole("button", { name: "Add value" })).toBeFocused()
  await press(page, secrets.getByRole("button", { name: "Review change" }))
  await enterCode(page)
  const save = page.getByRole("dialog", { name: "Save the secrets of shop" })
  await press(page, save.getByRole("button", { name: "Apply" }))
  await expect(save.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(save).toBeHidden()
  await expect(sheet, "Escape closes the change dialog and not the sheet under it").toBeVisible()
  await expect(edit).toBeFocused()

  const rotate = sheet.getByRole("button", { name: "Rotate key" })
  await press(page, rotate)
  const confirm = page.getByRole("dialog", { name: "Rotate the deploy key of shop" })
  await press(page, confirm.getByRole("button", { name: "Review change" }))
  await press(page, confirm.getByRole("button", { name: "Apply" }))
  const access = page.getByRole("dialog", { name: "Add this deploy key to the Git host" })
  await expect(access.getByLabel("Deploy key", { exact: true })).toHaveValue(m12.deployKey.publicKey)
  await page.keyboard.press("Escape")
  await expect(access).toBeHidden()
  await expect(sheet).toBeVisible()
  expect(seen.planned).toEqual([
    { action: "stacks.stack.set-secrets", input: { name: "shop", env: { DATABASE_URL: "postgresql://new" }, removeEnv: ["SMTP_PASSWORD"] } },
    { action: "stacks.stack.rotate-key", input: { name: "shop" } },
  ])
})

test("edit a stack, then delete it with its volumes, by keyboard", async ({ page }) => {
  const seen = await open(page)
  const actions = page.getByRole("button", { name: "Actions for shop" })
  await press(page, actions)
  await expect(page.getByRole("menuitem", { name: "Deploy" })).toBeFocused()
  await page.keyboard.press("End")
  await page.keyboard.press("ArrowUp")
  await expect(page.getByRole("menuitem", { name: "Edit", exact: true })).toBeFocused()
  await page.keyboard.press("Enter")
  const edit = page.getByRole("dialog", { name: "Edit stack shop" })
  await expect(edit.getByLabel("Repository")).toBeFocused()
  await tabTo(page, edit.getByLabel("Branch"))
  await page.keyboard.press("Control+A")
  await page.keyboard.type("release")
  await tabTo(page, edit.getByLabel("Sign-in"))
  await page.keyboard.press("Enter")
  await expect(page.getByRole("option", { name: "Deploy key (SSH)" })).toBeFocused()
  await page.keyboard.press("ArrowUp")
  await expect(page.getByRole("option", { name: "HTTPS user and token" })).toBeFocused()
  await page.keyboard.press("Enter")
  await expect(edit.getByLabel("Sign-in"), "the select gives the focus back once it has closed").toBeFocused()
  await expect(edit.getByLabel("Host key line (optional)")).toHaveCount(0)
  await tabTo(page, edit.getByRole("switch", { name: "Deploy new commits automatically" }))
  await page.keyboard.press("Space")
  await press(page, edit.getByRole("button", { name: "Review change" }))
  await press(page, page.getByRole("dialog", { name: "Edit stack shop" }).getByRole("button", { name: "Apply" }))
  await expect(page.getByTestId("change-done")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(actions).toBeFocused()

  await page.keyboard.press("Enter")
  await expect(page.getByRole("menuitem", { name: "Deploy" })).toBeFocused()
  await page.keyboard.press("End")
  await expect(page.getByRole("menuitem", { name: "Delete" })).toBeFocused()
  await page.keyboard.press("Enter")
  const remove = page.getByRole("dialog", { name: "Delete stack shop" })
  await tabTo(page, remove.getByRole("checkbox", { name: "Also delete the volumes" }))
  await page.keyboard.press("Space")
  await expect(remove.getByText("Deleting the volumes cannot be undone")).toBeVisible()
  await press(page, remove.getByRole("button", { name: "Review change" }))
  const phrase = remove.getByLabel("Type shop to confirm")
  await expect(phrase).toBeVisible()
  await expect(remove.getByRole("button", { name: "Delete" })).toBeDisabled()
  await tabTo(page, phrase)
  await page.keyboard.type("shop")
  seen.stack = null
  await press(page, remove.getByRole("button", { name: "Delete" }))
  await expect(remove.getByTestId("change-done")).toBeVisible()
  await expect(page.getByText("No stacks yet")).toBeAttached()
  await page.keyboard.press("Escape")
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(page.getByRole("heading", { name: "Stacks", exact: true }), "the row that had the focus is gone").toBeFocused()
  expect(seen.planned).toEqual([
    { action: "stacks.stack.edit", input: { name: "shop", branch: "release", auth: "token", knownHosts: "", autoDeploy: false } },
    { action: "stacks.stack.delete", input: { name: "shop", deleteVolumes: true } },
  ])
  expect(seen.confirmations).toEqual([undefined, "shop"])
})

for (const vp of VIEWPORTS) {
  test(`no sideways scroll at ${vp.width}`, async ({ page }) => {
    const seen = await open(page)
    seen.refused = true
    await page.setViewportSize(vp)
    expect(await escaping(page)).toEqual([])
    await theName(page).click()
    const sheet = theSheet(page)
    await expect(sheet.getByRole("table", { name: "Deploy history" })).toBeVisible()
    expect(await sheet.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true)
    await sheet.getByRole("button", { name: "Deploy", exact: true }).click()
    const change = page.getByRole("dialog", { name: `Deploy shop at ${SHORT}` })
    await expect(change.getByRole("table", { name: "Refused keys" })).toBeVisible()
    expect(await change.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true)
  })
}
