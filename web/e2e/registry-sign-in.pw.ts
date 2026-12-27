import { expect, test, type Locator, type Page, type Route } from "@playwright/test"
import * as m12 from "../src/modules/m12-fixtures"
import { dockerOf, HOST_ID, mockApi } from "./fixtures"
import { escaping } from "./page-checks"

// The registry sign-ins of a host by the keyboard alone: one made in the tab after a refused
// password, replaced and removed, and one made from an image, whose state follows by itself.
// Then what a viewer and an operator see of them, and the way from a failed deploy to the tab.
const url = (path: string) => `http://127.0.0.1:${process.env.E2E_PORT}${path}`
const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: status < 400 ? "application/json" : "application/problem+json", body: JSON.stringify(body) })
const problem = (route: Route, status: number, code: string, detail: string, errors?: object[]) => json(route, { type: "about:blank", title: detail, status, detail, code, errors }, status)

const FAILED = m12.refusedDeploys.default
const STACK = m12.stacksBehind[0]!

// tabTo presses Tab until target has the focus, as a keyboard user reaches it.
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

interface Start {
  path: string
  scope?: true | "operate" | "read"
  signIns?: m12.M12SignIn[]
  updates?: m12.M12ImageUpdates
}

// open shows path of a host whose registries keep images back. What it answers stands in the
// result, where a test changes it.
async function open(page: Page, { path, scope = true, signIns = [], updates = m12.imagesRefused }: Start) {
  const host = {
    signIns,
    updates,
    // What the next plans of a sign-in are refused with.
    refusal: null as m12.M12SignInRefusal | null,
    planned: [] as { action: string; input: Record<string, string> }[],
    // How often the sign-ins were read, and a code was accepted.
    listed: 0,
    codes: 0,
  }
  const changes = new Map<string, object>([[FAILED.id, FAILED]])
  await mockApi(page, { signedIn: true, m12: scope })
  for (const [name, list] of Object.entries(dockerOf(updates))) await page.route(new RegExp(`/resources/docker/${name}$`), (r) => json(r, { [name]: list }))
  await page.route(/\/actions\/docker\.images\.updates\/v1\/read$/, (r) => json(r, { output: host.updates }))
  await page.route(/\/actions\/docker\.registry\.list\/v1\/read$/, (r) => {
    host.listed++
    return json(r, { output: { registries: host.signIns } })
  })
  await page.route(/\/api\/v1\/auth\/step-up$/, (r) => {
    host.codes++
    return json(r, { elevatedUntil: "2099-01-01T00:00:00Z" })
  })
  await page.route(/\/actions\/docker\.registry\.(login|logout)\/v1\/plan$/, (r) => {
    const signsIn = r.request().url().includes(".login/")
    if (signsIn && host.codes === 0) return problem(r, 403, "auth.step_up_required", "Enter a fresh authenticator code")
    const { input } = r.request().postDataJSON() as { input: Record<string, string> }
    const plan = signsIn ? m12.registryPlans.first : m12.registryPlans.signOut
    host.planned.push({ action: plan.action, input })
    if (signsIn && host.refusal !== null) return problem(r, 422, host.refusal.code, host.refusal.detail, host.refusal.errors)
    return json(r, plan)
  })
  await page.route(/\/actions\/docker\.registry\.(login|logout)\/v1\/apply$/, (r) => {
    const { action, input } = host.planned[host.planned.length - 1]!
    const { registry, user } = input
    const former = host.signIns.filter((s) => s.registry !== registry)
    const signsIn = action === "docker.registry.login"
    host.signIns = signsIn ? [...former, { registry: registry!, user: user!, setAt: m12.m12Now, state: "accepted", stateAt: m12.m12Now }] : former
    if (signsIn) host.updates = m12.imagesAskedAgain
    const change = { ...FAILED, id: `change-${changes.size}`, action, state: "completed", error: null, output: signsIn ? { registry, user, state: "accepted", replaced: former.length < host.signIns.length } : { registry, user } }
    changes.set(change.id, change)
    return json(r, change)
  })
  await page.route(/\/actions\/stacks\.stack\.list\/v1\/read$/, (r) => json(r, { output: { stacks: [STACK] } }))
  await page.route(/\/actions\/stacks\.stack\.deploy\/v1\/plan$/, (r) => json(r, { ...m12.registryPlans.first, action: FAILED.action, diff: [{ op: "+", text: "service web: image changed" }] }))
  await page.route(/\/actions\/stacks\.stack\.deploy\/v1\/apply$/, (r) => json(r, FAILED, 202))
  await page.route(/\/api\/v1\/changes\/[^/]+$/, (r) => json(r, changes.get(r.request().url().split("/").pop()!)))
  await page.route(/\/api\/v1\/changes\/[^/]+\/effects$/, (r) => json(r, { effects: [] }))
  await page.goto(url(path))
  return host
}

const docker = (tab: string) => `/hosts/${HOST_ID}/docker?tab=${tab}`
const theToast = (page: Page, title: string) => page.locator(".dr-toast-title", { hasText: title })
const theTable = (page: Page) => page.getByRole("table", { name: "Registry sign-ins" })
const theDialog = (page: Page, name: string) => page.getByRole("dialog", { name, exact: true })

// typeCode answers the code dialog, under which the form does not say that it asks.
async function typeCode(page: Page, form: Locator) {
  await expect(page.getByRole("textbox", { name: "Authenticator code" })).toBeFocused()
  await expect(form.getByText(/^Asking /)).toHaveCount(0)
  await page.keyboard.type("123456")
  await page.keyboard.press("Enter")
}

test("an admin signs in after a refused password, replaces the sign-in and removes it", async ({ page }) => {
  const host = await open(page, { path: docker("registries") })
  await expect(page.getByText("No registry sign-ins")).toBeVisible()
  const add = page.getByRole("button", { name: "Sign in to a registry" })
  await press(page, add)
  const form = theDialog(page, "Sign in to a registry")
  await expect(form.getByLabel("Registry")).toBeFocused()
  await page.keyboard.type("ghcr.io")
  await page.keyboard.press("Tab")
  await page.keyboard.type("acme-bot")
  await page.keyboard.press("Tab")
  await page.keyboard.type("wrong")
  host.refusal = m12.signInRefusals.password
  await page.keyboard.press("Enter")
  await typeCode(page, form)
  const password = form.getByLabel("Password or token")
  await expect(form.getByText(host.refusal.detail)).toBeVisible()
  await expect(password).toBeFocused()
  expect(await form.getByRole("textbox").evaluateAll((all) => all.map((el) => (el as HTMLInputElement).value))).toEqual(["ghcr.io", "acme-bot", "wrong"])

  host.refusal = null
  await page.keyboard.press("ControlOrMeta+a")
  await page.keyboard.type("right")
  await page.keyboard.press("Enter")
  const review = theDialog(page, "Sign in to ghcr.io")
  await expect(review.getByLabel("Planned changes")).toContainText("which ghcr.io just accepted")
  await press(page, review.getByRole("button", { name: "Apply" }))
  await expect(theToast(page, "Signed in to ghcr.io")).toBeVisible()
  await expect(theTable(page).getByRole("row", { name: /ghcr\.io/ })).toContainText("Accepted")
  await expect(add).toBeFocused()
  expect(host.codes, "one code is enough while the step-up lasts").toBe(1)

  const replace = theTable(page).getByRole("button", { name: "Replace the sign-in to ghcr.io" })
  await press(page, replace)
  const again = theDialog(page, "Replace the sign-in to ghcr.io")
  await expect(again.getByLabel("Registry")).toHaveCount(0)
  await expect(again.getByLabel("User")).toHaveValue("acme-bot")
  await tabTo(page, again.getByLabel("Password or token"))
  await page.keyboard.type("newer")
  await page.keyboard.press("Enter")
  await press(page, review.getByRole("button", { name: "Apply" }))
  await expect(review).toBeHidden()
  await expect(replace).toBeFocused()

  await press(page, theTable(page).getByRole("button", { name: "Remove the sign-in to ghcr.io" }))
  const removal = theDialog(page, "Remove the sign-in to ghcr.io")
  await expect(removal.getByLabel("Planned changes")).toContainText("shop-web-1, shop-worker-1")
  await expect(removal.getByRole("button", { name: "Remove" })).toBeDisabled()
  await tabTo(page, removal.getByLabel("Type ghcr.io to confirm"))
  await page.keyboard.type("ghcr.io")
  await press(page, removal.getByRole("button", { name: "Remove" }))
  await expect(theToast(page, "Sign-in to ghcr.io removed")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(page.getByText("No registry sign-ins")).toBeVisible()
  await expect(add).toBeFocused()
  expect(host.planned).toEqual([
    ...["wrong", "right", "newer"].map((typed) => ({ action: "docker.registry.login", input: { registry: "ghcr.io", user: "acme-bot", password: typed } })),
    { action: "docker.registry.logout", input: { registry: "ghcr.io" } },
  ])
})

// Containers and Projects show the same offers, with another element for the name.
for (const { tab, of, name, found } of [
  { tab: "containers", of: (page: Page) => page.getByRole("row", { name: /shop-web-1/ }), name: (row: Locator) => row.getByRole("link", { name: "shop-web-1" }), found: "Current" },
  { tab: "projects", of: (page: Page) => page.getByRole("region", { name: "Project shop" }), name: (card: Locator) => card.getByText("shop", { exact: true }).first(), found: "No updates" },
]) {
  test(`a sign-in from an image in ${tab} is followed by its state without a click`, async ({ page }) => {
    const host = await open(page, { path: docker(tab), signIns: m12.signInsDefault })
    const place = of(page)
    const why = place.getByRole("button", { name: "Why the image is unknown to ghcr.io" })
    await press(page, why)
    await press(page, page.getByRole("button", { name: "Sign in to ghcr.io" }))
    const form = theDialog(page, "Sign in to a registry")
    await expect(form.getByText("ghcr.io gives acme/shop-web:3.2 only to a signed-in account, or has no such image.")).toBeVisible()
    await expect(form.getByLabel("Registry")).toHaveValue("ghcr.io")
    await expect(form.getByLabel("User")).toBeFocused()
    await page.keyboard.type("acme-bot")
    await page.keyboard.press("Tab")
    await page.keyboard.type("right")
    await page.keyboard.press("Enter")
    await typeCode(page, form)
    await press(page, theDialog(page, "Sign in to ghcr.io").getByRole("button", { name: "Apply" }))
    await expect(place.getByText("Checking again")).toBeVisible()
    await expect(why).toHaveCount(0)
    await expect(name(place), "the name in the same row has the focus").toBeFocused()

    // The controller's check has gone through.
    host.updates = { ...m12.imagesRefused, references: m12.imagesRefused.references.map((r) => (r.projects.includes("shop") ? { ...r, status: "current", reason: "" } : r)), containers: m12.imagesRefused.containers.map((c) => (c.project === "shop" ? { ...c, status: "current" } : c)) }
    await expect(place.getByText(found)).toBeVisible({ timeout: 15_000 })
    await expect(name(place), "and keeps it").toBeFocused()
  })
}

test("a registry that nobody knows is not filled in, and its name has to be typed", async ({ page }) => {
  const host = await open(page, { path: docker("containers"), signIns: m12.signInsDefault, updates: m12.imagesLookAlike })
  await press(page, page.getByRole("button", { name: "Why the image is unknown to ghcr.io.packages-cdn.example" }))
  await press(page, page.getByRole("button", { name: "Sign in to ghcr.io.packages-cdn.example" }))
  const form = theDialog(page, "Sign in to a registry")
  await expect(form.getByText("Whoever writes the repository of stack shop chose this image and its registry. Enter the registry below only if you know whose it is.")).toBeVisible()
  const registry = form.getByLabel("Registry")
  await expect(registry).toBeFocused()
  await expect(registry).toHaveValue("")
  await page.keyboard.type("ghcr.io.packages-cdn.example")
  await expect(form.getByText("Did you mean ghcr.io? The password is sent to ghcr.io.packages-cdn.example.")).toBeVisible()
  expect(host.planned).toEqual([])
})

for (const scope of ["read", "operate"] as const) {
  test(`one with ${scope} sees the states, and no sign-ins, no offer and no way to them`, async ({ page }) => {
    const host = await open(page, { path: docker("registries"), scope, signIns: m12.signInsDefault })
    const tabs = page.getByRole("tablist", { name: "Docker" }).getByRole("tab")
    await expect(tabs).toHaveText(["Containers", "Images", "Networks", "Volumes", "Projects"])
    await expect(page.getByRole("tab", { name: "Containers" })).toHaveAttribute("aria-selected", "true")
    await expect(page.getByRole("table", { name: "Docker containers" }).getByText("Unknown: registry sign-in refused")).toBeVisible()
    const offers = page.getByRole("button", { name: /sign[ -]in/i })
    await expect(offers).toHaveCount(0)
    await page.getByRole("tab", { name: "Projects" }).click()
    await expect(page.getByText("registry.gitlab.com: registry sign-in refused")).toBeVisible()
    await expect(offers).toHaveCount(0)
    expect(host.listed, "the sign-ins are not asked for").toBe(0)

    const hosts = page.waitForResponse(/\/actions\/core\.host\.list\/v1\/read$/)
    await page.goto(url(`/changes/${FAILED.id}`))
    await expect(page.getByRole("alert")).toContainText("an admin can sign in under Registries")
    await hosts
    await expect(page.getByRole("link", { name: "Registry sign-ins" })).toHaveCount(0)
  })
}

for (const width of [1440, 375]) {
  test(`after a failed deploy an admin comes to the tab at ${width} px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 812 })
    await open(page, { path: `/hosts/${HOST_ID}/stacks`, signIns: m12.signInsDefault })
    const arrives = async () => {
      await expect(page).toHaveURL(new RegExp(`/hosts/${HOST_ID}/docker\\?tab=registries$`))
      await expect(theTable(page)).toBeVisible()
      const tab = page.getByRole("tab", { name: "Registries" })
      await expect(tab).toHaveAttribute("aria-selected", "true")
      await expect(tab).toBeInViewport({ ratio: 1 })
      expect(await escaping(page)).toEqual([])
    }
    await press(page, page.getByRole("button", { name: STACK.name, exact: true }))
    await press(page, page.getByRole("dialog", { name: STACK.name, exact: true }).getByRole("button", { name: "Deploy", exact: true }))
    const deploy = page.getByRole("dialog", { name: /^Deploy / })
    await press(page, deploy.getByRole("button", { name: "Apply" }))
    await expect(deploy.getByRole("alert")).toContainText("ghcr.io refused the image of service web in project shop")
    await press(page, deploy.getByRole("link", { name: "Registry sign-ins" }))
    await arrives()
    await page.goto(url(`/changes/${FAILED.id}`))
    await press(page, page.getByRole("link", { name: "Registry sign-ins" }))
    await arrives()
  })
}
