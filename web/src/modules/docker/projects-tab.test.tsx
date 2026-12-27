import { screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import { axe } from "vitest-axe"
import { formatTime } from "@/lib/format"
import { renderWithProviders, stubFetch, type FetchCall, type StubHandler } from "@/test/utils"
import { imagesNeverChecked } from "@/modules/m12-fixtures"
import { dkProject } from "./fixtures"
import { ProjectsTab } from "./projects-tab"
import type { DockerProject } from "./types"
import { useImageUpdates } from "./use-image-updates"

const PT_LIST = "GET /api/v1/hosts/h1/resources/docker/projects"
const PT_RAN = "2026-10-29T12:00:00Z"

function ptPlan(call: FetchCall) {
  const action = call.path.split("/")[6] ?? ""
  return { body: { planId: "p1", hostId: "h1", action, version: 1, inputHash: "h", diff: [{ op: "~", text: action }], guards: [], expiresAt: "2026-10-30T09:00:00Z", confirmation: null } }
}

function ptProjects(): DockerProject[] {
  return [
    dkProject({
      name: "blog", directory: "/srv/blog", files: ["/srv/blog/compose.yaml", "/srv/blog/compose.prod.yaml"], envFiles: ["/srv/blog/.env"],
      profiles: ["web"], configHash: "abc123", hashChanged: true, containers: ["blog-web-1", "blog-db-1"], running: 1, lastRun: PT_RAN, lastChange: "c-up",
    }),
    dkProject({
      name: "mail", directory: "/srv/mail", files: ["/srv/mail/compose.yaml"], envFiles: [], profiles: [], configHash: "", hashChanged: false,
      containers: [], running: 0, lastRun: undefined,
    }),
  ]
}

function PtTab() {
  return <ProjectsTab hostId="h1" updates={useImageUpdates("h1")} isUpdating={() => false} onUpdate={() => {}} onWindow={() => {}} onSignIn={() => undefined} />
}

function ptRender(projects: DockerProject[] = ptProjects(), routes: Record<string, StubHandler> = {}) {
  const calls = stubFetch({
    [PT_LIST]: { body: { projects } },
    "POST /api/v1/hosts/h1/actions/docker.images.updates/v1/read": { body: { output: imagesNeverChecked } },
    "GET /api/v1/hosts/h1/modules/docker/availability": { body: { module: "docker", available: true, reason: null, actions: [] } },
    "POST /api/v1/hosts/h1/actions/docker.compose.up/v1/plan": ptPlan,
    "POST /api/v1/hosts/h1/actions/docker.compose.down/v1/plan": ptPlan,
    "POST /api/v1/hosts/h1/actions/docker.compose.pull/v1/plan": ptPlan,
    "POST /api/v1/hosts/h1/actions/docker.compose.restart/v1/plan": ptPlan,
    ...routes,
  })
  renderWithProviders(<PtTab />)
  return calls
}

async function ptProject(name: string): Promise<HTMLElement> {
  return screen.findByRole("region", { name: `Project ${name}` })
}

function ptValue(section: HTMLElement, label: string, value: string): string | null | undefined {
  return within(section).getByLabelText(`${label}: ${value}`).lastElementChild?.textContent
}

function ptPlanned(calls: FetchCall[]): { path: string; body: unknown }[] {
  return calls.filter((c) => c.method === "POST" && c.path.endsWith("/plan")).map((c) => ({ path: c.path, body: c.body }))
}

test("shows each project's files, containers and last run", async () => {
  ptRender()
  const blog = await ptProject("blog")
  expect(ptValue(blog, "Directory", "/srv/blog")).toBe("/srv/blog")
  expect(ptValue(blog, "Compose files", "/srv/blog/compose.yaml, /srv/blog/compose.prod.yaml")).toBe("/srv/blog/compose.yaml, /srv/blog/compose.prod.yaml")
  expect(ptValue(blog, "Env files", "/srv/blog/.env")).toBe("/srv/blog/.env")
  expect(ptValue(blog, "Containers", "blog-web-1, blog-db-1")).toBe("blog-web-1, blog-db-1")
  expect(ptValue(blog, "Last change by Darkpanel", formatTime(PT_RAN))).toBe(formatTime(PT_RAN))
  expect(within(blog).getByText("1 of 2 running").textContent).toBe("1 of 2 running")
  const mail = await ptProject("mail")
  expect(ptValue(mail, "Env files", "none")).toBe("none")
  expect(ptValue(mail, "Containers", "none")).toBe("none")
  expect(ptValue(mail, "Last change by Darkpanel", "never")).toBe("never")
  expect(within(blog).getByRole("link", { name: "View change" }).getAttribute("href")).toBe("/changes/c-up")
  expect(within(mail).queryByRole("link", { name: "View change" })).toBeNull()
})

test("a changed hash and unreadable files are called out", async () => {
  ptRender()
  const blog = await ptProject("blog")
  expect(within(blog).getByText("The project's files changed since the last Up in Darkpanel. Its plan says what differs.").textContent).toBe("The project's files changed since the last Up in Darkpanel. Its plan says what differs.")
  expect(within(blog).queryByText("The project's files cannot be read.")).toBeNull()
  const mail = await ptProject("mail")
  expect(within(mail).getByText("The project's files cannot be read.").textContent).toBe("The project's files cannot be read.")
  expect(within(mail).queryByText("The project's files changed since the last Up in Darkpanel. Its plan says what differs.")).toBeNull()
})

test("says why the files of a project are refused, and how many containers fail their health check", async () => {
  ptRender([dkProject({ name: "shop", filesIssue: "/srv/shop/.env is a symlink; put what it leads to in its place", containers: ["shop-web-1", "shop-db-1"], running: 2, unhealthy: 1 })])
  const shop = await ptProject("shop")
  expect(within(shop).getByText("No Compose action can run: /srv/shop/.env is a symlink; put what it leads to in its place.")).toBeTruthy()
  expect(within(shop).getByText("2 of 2 running, 1 unhealthy").closest("[data-status]")?.getAttribute("data-status")).toBe("warn")
})

test("says so when no Compose project was found", async () => {
  ptRender([])
  expect((await screen.findByText("No Compose projects")).textContent).toBe("No Compose projects")
})

test("shows the reason when the projects cannot be read", async () => {
  ptRender([], {
    [PT_LIST]: { status: 503, body: { type: "about:blank", title: "Docker unavailable", status: 503, detail: "the Docker daemon is not reachable", code: "docker.engine_unavailable" } },
  })
  expect(await within(await screen.findByRole("alert")).findByText("Couldn't load the projects: the Docker daemon is not reachable")).toBeTruthy()
})

test.each([
  ["Up", "docker.compose.up", "Start project blog"],
  ["Down", "docker.compose.down", "Take down project blog"],
  ["Pull", "docker.compose.pull", "Pull images of project blog"],
  ["Restart", "docker.compose.restart", "Restart project blog"],
])("%s plans %s with the project name and leaves the stored profiles alone", async (button, action, title) => {
  const calls = ptRender()
  await ptProject("blog")
  await userEvent.setup().click(screen.getByRole("button", { name: `${button} blog` }))
  const dialog = await screen.findByRole("dialog", { name: title })
  await within(dialog).findByLabelText("Planned changes")
  expect(ptPlanned(calls)).toEqual([{ path: `/api/v1/hosts/h1/actions/${action}/v1/plan`, body: { input: { project: "blog" } } }])
})

test.each([
  ["a new list", "web, worker", ["web", "worker"]],
  ["extra spaces and an empty entry", "  web ,, worker  ", ["web", "worker"]],
  ["an emptied field", "", []],
])("%s typed in Profiles replaces the stored list in the input", async (_name, typed, want) => {
  const calls = ptRender()
  const blog = await ptProject("blog")
  const user = userEvent.setup()
  const field = within(blog).getByLabelText("Profiles")
  expect((field as HTMLInputElement).value).toBe("web")
  await user.clear(field)
  if (typed !== "") await user.type(field, typed)
  await user.click(within(blog).getByRole("button", { name: "Restart blog" }))
  await within(await screen.findByRole("dialog", { name: "Restart project blog" })).findByLabelText("Planned changes")
  expect(ptPlanned(calls).map((c) => c.body)).toEqual([{ input: { project: "blog", profiles: want } }])
})

test("typing the stored list again sends no profiles", async () => {
  const calls = ptRender()
  const blog = await ptProject("blog")
  const user = userEvent.setup()
  const field = within(blog).getByLabelText("Profiles")
  await user.clear(field)
  await user.type(field, "web")
  await user.click(within(blog).getByRole("button", { name: "Pull blog" }))
  await within(await screen.findByRole("dialog", { name: "Pull images of project blog" })).findByLabelText("Planned changes")
  expect(ptPlanned(calls).map((c) => c.body)).toEqual([{ input: { project: "blog" } }])
})

test("the projects have no accessibility violations", async () => {
  ptRender()
  await ptProject("blog")
  expect(await axe(screen.getByRole("list", { name: "Compose projects" }))).toHaveNoViolations()
})

test("a host on which Compose cannot run says why and disables what needs it", async () => {
  const issue = { reason: "/usr/local/lib/docker/cli-plugins/docker-compose is a symlink", command: "sudo rm /usr/local/lib/docker/cli-plugins/docker-compose" }
  ptRender(ptProjects(), { "GET /api/v1/hosts/h1/resources/docker/engine": { body: { available: true, containers: 2, running: 1, images: 3, composeIssue: issue } } })
  const blog = await ptProject("blog")
  expect(await screen.findByText("Compose cannot run on this host")).toBeTruthy()
  expect(screen.getByText(`${issue.reason}.`)).toBeTruthy()
  const command = screen.getByRole("group", { name: "Run on the host" })
  expect(within(command).getByText(issue.command)).toBeTruthy()
  for (const verb of ["Up", "Down", "Pull", "Restart"]) expect((within(blog).getByRole("button", { name: `${verb} blog` }) as HTMLButtonElement).disabled).toBe(true)
  expect(await axe(command.parentElement!)).toHaveNoViolations()
})

test.each([
  ["says what did not go on running", ["container blog-web-1 keeps restarting"]],
  ["says nothing of what runs", undefined],
])("an up that completed %s", async (_name, ended) => {
  const change = { id: "c1", hostId: "h1", action: "docker.compose.up", version: 1, class: "irreversible", state: "completed", error: null, revertDeadline: null, output: { project: "blog", containers: [], ended } }
  ptRender(ptProjects(), {
    "POST /api/v1/hosts/h1/actions/docker.compose.up/v1/apply": { body: change },
    "GET /api/v1/changes/c1": { body: change },
  })
  await ptProject("blog")
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Up blog" }))
  const dialog = await screen.findByRole("dialog", { name: "Start project blog" })
  await user.click(await within(dialog).findByRole("button", { name: "Apply" }))
  await within(dialog).findByText("Change completed.")
  if (ended === undefined) expect(within(dialog).queryByText("Not everything goes on running")).toBeNull()
  else expect(await within(dialog).findByText("container blog-web-1 keeps restarting")).toBeTruthy()
})
