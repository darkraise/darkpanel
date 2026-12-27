import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent, { type UserEvent } from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { Route, Routes } from "react-router"
import { afterEach, describe, expect, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { imagesAskedAgain, imagesCurrent, imagesEvery, imagesLookAlike, imagesNeverChecked, imagesRefused, m12Now, registryPlans, signInsDefault } from "@/modules/m12-fixtures"
import { makeChange, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { dkContainer, dkProject } from "./fixtures"
import type { ImageUpdates, ProjectUpdate } from "./image-updates"
import DockerRoutes from "./routes"
import { dockerKey } from "./types"

const HOST = "/api/v1/hosts/h1"
const READ = `POST ${HOST}/actions/docker.images.updates/v1/read`
const CHECK = `POST ${HOST}/actions/docker.images.check/v1/read`
const ok = (output: unknown): StubResponse => ({ body: { output } })
const broken: StubHandler = { status: 503, body: { type: "about:blank", title: "Unavailable", status: 503, detail: "the Docker Engine does not answer", code: "docker.engine_unavailable" } }

// changes plans and applies action, which ends completed.
function changes(action: string): Record<string, StubHandler> {
  const change = makeChange(action, null, { id: `c-${action}`, hostId: "h1", class: "compensable", state: "completed" })
  return {
    [`POST ${HOST}/actions/${action}/v1/plan`]: { body: makePlan(action, { hostId: "h1" }) },
    [`POST ${HOST}/actions/${action}/v1/apply`]: { status: 202, body: change },
    [`GET /api/v1/changes/${change.id}`]: { body: change },
  }
}

const service = ({ name, project }: { name: string; project?: string }) => (project === undefined ? undefined : name === project ? "db" : name.slice(project.length + 1).replace(/-\d+$/, ""))
const directory = ({ project, owner, target }: ProjectUpdate) => (owner === "docker" ? `/srv/${project}` : `/var/lib/darkpanel-data/${owner}/${target}`)

function setup(updates: ImageUpdates, { scope = "admin", routes = {} }: { scope?: Scope; routes?: Record<string, StubHandler> } = {}) {
  const available = (module: string) => ({ [`GET ${HOST}/modules/${module}/availability`]: { body: { module, available: true, reason: null, actions: [] } } })
  const calls = stubFetch({
    [`GET ${HOST}/resources/docker/containers`]: { body: { containers: updates.containers.map((c) => dkContainer({ id: c.name, name: c.name, image: c.ref, project: c.project, service: service(c) })) } },
    [`GET ${HOST}/resources/docker/projects`]: {
      body: { projects: updates.projects.map((p) => dkProject({ name: p.project, directory: directory(p), containers: updates.containers.filter((c) => c.project === p.project).map((c) => c.name) })) },
    },
    ...available("docker"),
    ...available("stacks"),
    ...available("databases"),
    [READ]: ok(updates),
    ...routes,
  })
  const result = renderWithProviders(
    <>
      <Routes>
        <Route path="/hosts/:hostId/docker/*" element={<DockerRoutes hostId="h1" />} />
      </Routes>
      <Toaster />
    </>,
    { path: "/hosts/h1/docker", hostScope: scope },
  )
  const sent = (suffix: string) => calls.filter((c) => c.method === "POST" && c.path.endsWith(suffix)).map((c) => ({ path: c.path, body: c.body }))
  return { calls, sent, user: userEvent.setup(), ...result }
}

const table = () => screen.findByRole("table", { name: "Docker containers" })
// The other links lead from an update to its project.
const names = async () => within(await table()).getAllByRole("link").filter((l) => l.getAttribute("aria-label") === null).map((l) => l.textContent)
const checkNow = () => screen.findByRole("button", { name: "Check now" })
const toasted = (text: string) => waitFor(() => expect([...document.querySelectorAll(".dr-toast-title")].map((t) => t.textContent)).toContain(text))

async function project(user: UserEvent, name: string) {
  await user.click(await screen.findByRole("tab", { name: "Projects" }))
  return screen.findByRole("region", { name: `Project ${name}` })
}

afterEach(() => {
  act(() => void toast.dismiss())
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

describe("the Containers tab", () => {
  test("shows each container's state in words and narrows the list by it", async () => {
    vi.useFakeTimers({ now: Date.parse(m12Now), toFake: ["Date"] })
    const { user } = setup(imagesEvery)
    expect(await within(await table()).findByText("Unknown: rate limited")).toBeTruthy()
    expect(within(await table()).getByText(/^Asked again at \d\d:\d\d$/)).toBeTruthy()
    await user.click(screen.getByRole("tab", { name: "Update available" }))
    expect(await names()).toEqual(["darkpanel-db-shop-db", "shop-web-1"])
    expect(within(await table()).getByRole("link", { name: "Update available: go to project shop" })).toBeTruthy()
    await user.click(screen.getByRole("tab", { name: "Unknown or not found" }))
      expect(await names()).toEqual(["api-1", "cron-1", "legacy-1", "mailer-1", "monitoring-prometheus-1", "payroll-1", "reports-1", "tools-1"])
    expect(screen.getByText(/^Checked /)).toBeTruthy()
  })

  test("a container outside Compose says that it has an update and offers none", async () => {
    const proxy = { name: "proxy", ref: "nginx:1.27", status: "update_available" as const, update: true, updatable: false }
    setup({ ...imagesEvery, containers: [...imagesEvery.containers, proxy] })
    const containers = within(await table())
    await containers.findAllByText("Update available")
    const row = within(containers.getByRole("link", { name: "proxy" }).closest("tr")!)
    expect(row.getByText("Update available")).toBeTruthy()
    expect(row.getAllByRole("button").map((b) => b.getAttribute("aria-label"))).toEqual(["Stop proxy", "Restart proxy", "Remove proxy"])
    expect(containers.queryByRole("button", { name: /^Update/ })).toBeNull()
  })

  test("a filter that nothing matches says so", async () => {
    const { user } = setup(imagesCurrent)
    await user.click(await screen.findByRole("tab", { name: "Update available" }))
    expect(screen.getByText("No container has an update")).toBeTruthy()
    await user.click(screen.getByRole("tab", { name: "Unknown or not found" }))
    expect(screen.getByText("Every image could be checked")).toBeTruthy()
  })

  test("the first check asks every registry, keeps the focus while it runs and shows what it found", async () => {
    let answer: (r: StubResponse) => void = () => {}
    const { user, sent } = setup({ ...imagesNeverChecked, containers: imagesEvery.containers.map((c) => ({ ...c, status: "" })) }, { routes: { [CHECK]: () => new Promise<StubResponse>((r) => (answer = r)) } })
    expect(await screen.findByText("Not checked yet")).toBeTruthy()
    expect(screen.queryByRole("tablist", { name: "Updates filter" })).toBeNull()
    await user.click(await checkNow())
    expect((await screen.findByText("Checking, up to 5 min")).getAttribute("role")).toBe("status")
    const button = await checkNow()
    expect([document.activeElement === button, button.getAttribute("aria-busy")]).toEqual([true, "true"])
    await user.click(button)
    expect(sent("docker.images.check/v1/read")).toEqual([{ path: `${HOST}/actions/docker.images.check/v1/read`, body: { input: { force: true } } }])
    act(() => answer(ok(imagesEvery)))
    await toasted("Images checked")
    expect(screen.getAllByText("2 images have an update, 8 unknown").length).toBeGreaterThan(0)
    expect(within(await table()).getAllByText("Update available")).toHaveLength(2)
    expect(document.activeElement).toBe(button)
  })

  test("a check outlasts a change of tab, and a failed one says why", async () => {
    let answer: (r: StubResponse) => void = () => {}
    const { user } = setup(imagesCurrent, { routes: { [CHECK]: () => new Promise<StubResponse>((r) => (answer = r)) } })
    await user.click(await checkNow())
    await project(user, "shop")
    const panel = within(screen.getByRole("tabpanel", { name: "Projects" }))
    expect(panel.getByText("Checking, up to 5 min")).toBeTruthy()
    act(() => answer(broken as StubResponse))
    await toasted("Couldn't check the images")
    expect(screen.getAllByText("the Docker Engine does not answer").length).toBeGreaterThan(0)
    expect(panel.getByRole("button", { name: "Check now" }).getAttribute("aria-busy")).toBe("false")
  })

  test("when the updates cannot be read the containers stay, and Retry reads again", async () => {
    let fails = true
    const { user, client } = setup(imagesEvery, { routes: { [READ]: () => (fails ? (broken as StubResponse) : ok(imagesEvery)) } })
    expect((await screen.findByRole("alert")).textContent).toContain("Couldn't load the image updates")
    expect(await names()).toHaveLength(imagesEvery.containers.length)
    fails = false
    await user.click(screen.getByRole("button", { name: "Retry" }))
    const pinned = await within(await table()).findByText("Pinned")
    expect(screen.queryByRole("alert")).toBeNull()
    fails = true
    await act(() => client.invalidateQueries({ queryKey: dockerKey("h1", "updates") }))
    expect((await screen.findByRole("alert")).textContent).toContain("Couldn't load the image updates")
    expect(pinned.isConnected).toBe(true)
  })

  test("names of 60 characters keep their full text in a tooltip", async () => {
    const long = (prefix: string) => prefix.padEnd(60, "-segment")
    setup({ ...imagesEvery, containers: [{ name: `${long("project")}-web-1`, ref: "nginx:1.27", project: long("project"), status: "current", update: false, updatable: true }] })
    const containers = within(await table())
    for (const text of [`${long("project")}-web-1`, `${long("project")} / web`]) expect(containers.getByTitle(text).textContent).toBe(text)
  })
})

describe("an image that its registry keeps back", () => {
  const LOGIN = `${HOST}/actions/docker.registry.login/v1`
  const offers = async () => within(await table()).queryAllByRole("button", { name: /^(Sign in|Sign in again|Replace the sign-in) to / }).map((b) => b.textContent)

  test("offers an admin the sign-in, which makes way for the next check and leaves the focus in the row", async () => {
    let updates: ImageUpdates = imagesRefused
    const change = makeChange("docker.registry.login", { registry: "ghcr.io", user: "acme-bot", state: "accepted", replaced: false }, { id: "c-login", hostId: "h1" })
    const { user } = setup(imagesRefused, {
      routes: {
        [READ]: () => ok(updates),
        [`POST ${LOGIN}/plan`]: { body: { ...registryPlans.first, hostId: "h1" } },
        [`POST ${LOGIN}/apply`]: () => {
          updates = imagesAskedAgain
          return { body: change }
        },
        "GET /api/v1/changes/c-login": { body: change },
      },
    })
    await within(await table()).findByText("Unknown: rate limited")
    expect(await offers()).toEqual(["Replace the sign-in to Docker Hub", "Sign in again to registry.gitlab.com"])
    const row = within(await table()).getByRole("link", { name: "shop-web-1" }).closest("tr")!
    const why = within(row).getByRole("button", { name: "Why the image is unknown to ghcr.io" })
    const offer = async () => {
      await user.click(why)
      expect(await screen.findByText("An image that was built on this host needs nothing.")).toBeTruthy()
      await user.click(screen.getByRole("button", { name: "Sign in to ghcr.io" }))
    }
    await offer()
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("User")))
    await user.click(screen.getByRole("button", { name: "Cancel" }))
    await waitFor(() => expect(document.activeElement).toBe(why))
    await offer()
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("User")))
    await user.keyboard("acme-bot")
    await user.type(screen.getByLabelText("Password or token"), "ghp_secret{Enter}")
    const apply = await screen.findByRole("button", { name: "Apply" })
    await waitFor(() => expect(apply.hasAttribute("disabled")).toBe(false))
    await user.click(apply)
    await toasted("Signed in to ghcr.io")
    expect(await within(row).findByText("Checking again")).toBeTruthy()
    expect(await offers()).toEqual(["Replace the sign-in to Docker Hub", "Sign in again to registry.gitlab.com"])
    await waitFor(() => expect(document.activeElement).toBe(within(row).getByRole("link", { name: "shop-web-1" })))
  })

  test("a registry that nobody knows is named by the offer and left for the admin to type, who is asked for the one it looks like", async () => {
    const { user, sent } = setup(imagesLookAlike)
    await user.click((await screen.findAllByRole("button", { name: "Why the image is unknown to ghcr.io.packages-cdn.example" }))[0]!)
    await user.click(await screen.findByRole("button", { name: "Sign in to ghcr.io.packages-cdn.example" }))
    const form = within(await screen.findByRole("dialog", { name: "Sign in to a registry" }))
    expect(form.getByText(/^ghcr\.io\.packages-cdn\.example gives .* Whoever writes the repository of stack shop chose this image and its registry\./)).toBeTruthy()
    const registry = form.getByLabelText<HTMLInputElement>("Registry")
    expect([registry.value, document.activeElement]).toEqual(["", registry])
    await user.type(form.getByLabelText("User"), "acme-bot")
    await user.type(form.getByLabelText("Password or token"), "ghp_secret{Enter}")
    expect(form.getByText("Name the registry")).toBeTruthy()
    expect(sent("/plan")).toEqual([])
    await user.type(registry, "ghcr.io.packages-cdn.example")
    expect(form.getByText("Did you mean ghcr.io? The password is sent to ghcr.io.packages-cdn.example.")).toBeTruthy()
  })

  test("the offer of another password names the stored user", async () => {
    const { user } = setup(imagesRefused, { routes: { [`POST ${HOST}/actions/docker.registry.list/v1/read`]: ok({ registries: signInsDefault }) } })
    await user.click(await screen.findByRole("button", { name: "Sign in again to registry.gitlab.com" }))
    const form = within(await screen.findByRole("dialog", { name: "Replace the sign-in to registry.gitlab.com" }))
    expect(form.getByText("registry.gitlab.com no longer accepts the stored sign-in.")).toBeTruthy()
    expect((form.getByLabelText("User") as HTMLInputElement).value).toBe("gitlab+deploy-token-17")
  })

  test("a row that a check takes out of the filtered list leaves the focus in the list", async () => {
    let updates: ImageUpdates = imagesRefused
    const { user, client } = setup(imagesRefused, { routes: { [READ]: () => ok(updates) } })
    await user.click(await screen.findByRole("tab", { name: "Unknown or not found" }))
    within(await table()).getByRole("link", { name: "shop-web-1" }).focus()
    updates = { ...imagesRefused, containers: imagesRefused.containers.map((c) => (c.name === "shop-web-1" ? { ...c, status: "current" } : c)) }
    await act(() => client.invalidateQueries({ queryKey: dockerKey("h1", "updates") }))
    expect(await names()).not.toContain("shop-web-1")
    expect(document.activeElement).toBe(screen.getByRole("tabpanel", { name: "Unknown or not found" }))
  })

  test.each<Scope>(["read", "operate"])("shows its state and no offer with %s", async (scope) => {
    setup(imagesRefused, { scope })
    expect(await within(await table()).findByText("or there is no such image")).toBeTruthy()
    expect(await offers()).toEqual([])
  })
})

describe("the Projects tab", () => {
  test.each([
    ["shop", "stacks.stack.update", { name: "shop" }, "web: nginx:1.27, new image "],
    ["darkpanel-db-shop-db", "databases.instance.update", { name: "shop-db" }, "db: postgres:17, new image "],
    ["api", "docker.compose.update", { project: "api" }, "server: ghcr.io/acme/private-api:2.3, new image "],
  ])("updates %s through %s and says which services get a new image", async (name, action, input, image) => {
    const outdated = {
      ...imagesEvery,
      projects: imagesEvery.projects.map((p) => (p.project === "api" ? { ...p, updateAvailable: true } : p)),
      containers: imagesEvery.containers.map((c) => (c.project === "api" ? { ...c, name: "api-server-1", status: "update_available" as const, update: true } : c)),
    }
    const { user, sent } = setup(outdated, { routes: changes(action) })
    await user.click(within(await project(user, name)).getByRole("button", { name: `Update ${name}` }))
    const dialog = await screen.findByRole("dialog", { name: `Update project ${name}` })
    await within(dialog).findByLabelText("Planned changes")
    expect(within(within(dialog).getByRole("alert")).getAllByRole("listitem")[0]?.textContent).toMatch(new RegExp(`^${image}`))
    expect(sent("/plan")).toEqual([{ path: `${HOST}/actions/${action}/v1/plan`, body: { input } }])
  })

  test("an update whose dialog was closed goes on, and its end is told", async () => {
    let state = "applying"
    const change = () => makeChange("stacks.stack.update", null, { id: "c-run", hostId: "h1", class: "compensable", state })
    const { user, client } = setup(imagesEvery, {
      routes: { ...changes("stacks.stack.update"), [`POST ${HOST}/actions/stacks.stack.update/v1/apply`]: () => ({ status: 202, body: change() }), "GET /api/v1/changes/c-run": () => ({ body: change() }) },
    })
    await user.click(within(await project(user, "shop")).getByRole("button", { name: "Update shop" }))
    const apply = await screen.findByRole("button", { name: "Apply" })
    await waitFor(() => expect(apply.hasAttribute("disabled")).toBe(false))
    await user.click(apply)
    await within(await screen.findByRole("dialog")).findByRole("link", { name: "View change" })
    await user.keyboard("{Escape}")
    await user.click(await screen.findByRole("tab", { name: "Containers" }))
    const card = await project(user, "shop")
    expect(within(within(card).getByRole("status", { name: "Image updates of shop" })).getByText("Updating")).toBeTruthy()
    state = "completed"
    await act(() => client.invalidateQueries())
    await toasted("shop updated")
  })

  test("says how the last automatic update went and what the window is", async () => {
    const attempt = { project: "shop", digest: "", changeId: "c9", result: "started", code: "", at: imagesEvery.checkedAt }
    const { user } = setup({ ...imagesEvery, projects: imagesEvery.projects.map((p) => (p.project === "monitoring" ? { ...p, lastAttempt: attempt } : p)) })
    const shop = within(await project(user, "shop"))
    for (const text of ["Window open now", "Last attempt failed", "docker.image_gone"]) expect(shop.getByText(text)).toBeTruthy()
    expect(shop.getByRole("group", { name: "Automatic updates of shop" }).textContent).toContain("Daily from 03:00 to 05:00 on the host's clock")
    const monitoring = within(await project(user, "monitoring"))
    expect(monitoring.getByText("Last attempt started")).toBeTruthy()
    expect(monitoring.getByRole("link", { name: "View change" }).getAttribute("href")).toBe("/changes/c9")
  })

  test("another module's project points there and has none of Compose's buttons", async () => {
    const { user } = setup(imagesEvery)
    const db = within(await project(user, "darkpanel-db-shop-db"))
    expect(db.getByRole("link", { name: "shop-db" }).getAttribute("href")).toBe("/hosts/h1/databases")
    expect(db.getByRole("link", { name: "Set in the Databases tab" }).getAttribute("href")).toBe("/hosts/h1/databases")
    expect(db.getAllByRole("button").map((b) => b.getAttribute("aria-label"))).toEqual(["Update darkpanel-db-shop-db"])
    const stack = within(await project(user, "shop"))
    expect(stack.getByRole("link", { name: "shop" }).getAttribute("href")).toBe("/hosts/h1/stacks")
    expect(stack.getAllByRole("button").map((b) => b.getAttribute("aria-label"))).toEqual(["Update shop", "Change automatic updates of shop"])
    expect(within(await project(user, "api")).getByRole("button", { name: "Up api" })).toBeTruthy()
  })

  test.each<[string, StubHandler]>([
    ["load", () => new Promise<StubResponse>(() => {})],
    ["cannot be read", broken],
  ])("while the updates %s, another module's project still has none of Compose's buttons", async (_, answer) => {
    const { user } = setup(imagesEvery, { routes: { [READ]: answer } })
    const verbs = (card: HTMLElement) => within(card).queryAllByRole("button").map((b) => b.textContent)
    const db = await project(user, "darkpanel-db-shop-db")
    expect(within(db).getByRole("link", { name: "shop-db" }).getAttribute("href")).toBe("/hosts/h1/databases")
    expect(verbs(db)).toEqual([])
    const stack = await project(user, "shop")
    expect(within(stack).getByRole("link", { name: "shop" }).getAttribute("href")).toBe("/hosts/h1/stacks")
    expect(verbs(stack)).toEqual([])
    expect(verbs(await project(user, "api"))).toEqual(["Up", "Down", "Pull", "Restart"])
  })

  test("offers no update where the host would refuse it", async () => {
    const api = { ...imagesEvery.projects[0]!, updateAvailable: true }
    const { user } = setup({ ...imagesEvery, containers: [{ name: "web", ref: "nginx:1.27", project: "darkpanel", status: "update_available", update: true, updatable: false }], projects: [api, { ...api, project: "darkpanel", target: "darkpanel" }] })
    // Nothing runs that an update could recreate.
    expect(within(await project(user, "api")).queryByRole("button", { name: "Update api" })).toBeNull()
    const own = within(await project(user, "darkpanel"))
    expect(own.queryByRole("button", { name: "Update darkpanel" })).toBeNull()
    expect(own.queryByRole("group", { name: "Automatic updates of darkpanel" })).toBeNull()
    expect(own.queryByRole("button")).toBeNull()
  })

  test("the window form refuses less than an hour, then saves", async () => {
    const { user, sent } = setup(imagesEvery, { routes: changes("docker.project.autoupdate") })
    await user.click(within(await project(user, "monitoring")).getByRole("button", { name: "Change automatic updates of monitoring" }))
    const form = await screen.findByRole("dialog", { name: "Automatic updates for monitoring" })
    expect(within(form).queryByRole("button", { name: "Turn off" })).toBeNull()
    await user.type(within(form).getByLabelText("From"), "03:00")
    await user.type(within(form).getByLabelText("To"), "03:59")
    await user.click(within(form).getByRole("button", { name: "Review change" }))
    const to = within(form).getByLabelText("To")
    expect(document.getElementById(to.getAttribute("aria-describedby")!)?.textContent).toBe("The window is at least 1 hour long")
    expect(document.activeElement).toBe(to)
    expect(sent("/plan")).toEqual([])
    await user.clear(to)
    await user.type(to, "04:00")
    await user.click(within(form).getByRole("button", { name: "Review change" }))
    const apply = await screen.findByRole("button", { name: "Apply" })
    await waitFor(() => expect(apply.hasAttribute("disabled")).toBe(false))
    expect(sent("/plan")).toEqual([{ path: `${HOST}/actions/docker.project.autoupdate/v1/plan`, body: { input: { project: "monitoring", start: "03:00", end: "04:00" } } }])
    await user.click(apply)
    await toasted("Automatic updates for monitoring saved")
  })

  test("Turn off sends no window", async () => {
    const { user, sent } = setup(imagesEvery, { routes: changes("docker.project.autoupdate") })
    await user.click(within(await project(user, "shop")).getByRole("button", { name: "Change automatic updates of shop" }))
    await user.click(await screen.findByRole("button", { name: "Turn off" }))
    await screen.findByLabelText("Planned changes")
    expect(sent("/plan")).toEqual([{ path: `${HOST}/actions/docker.project.autoupdate/v1/plan`, body: { input: { project: "shop" } } }])
  })
})

test.each<[Scope, string[]]>([
  ["read", []],
  ["operate", ["Check now", "Update darkpanel-db-shop-db", "Update shop"]],
])("with %s every state shows and the buttons are %j", async (scope, buttons) => {
  const { user } = setup(imagesEvery, { scope })
  expect(await within(await table()).findByText("Unknown: unreachable")).toBeTruthy()
  await project(user, "shop")
  const named = within(screen.getByRole("tabpanel", { name: "Projects" })).queryAllByRole("button").map((b) => b.getAttribute("aria-label") ?? b.textContent)
  expect(named.filter((n) => /^(Check|Update|Change|Up|Down|Pull|Restart)\b/.test(n ?? ""))).toEqual(buttons)
  expect(screen.queryByText("Set in the Databases tab")).toBeNull()
  expect(screen.getByText("Last attempt failed")).toBeTruthy()
})
