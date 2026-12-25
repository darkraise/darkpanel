import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import type { ReactElement } from "react"
import { expect, test } from "vitest"
import { type FetchCall, makeChange, makeHost, makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { fwDocker, fwStatus } from "@/modules/firewall/fixtures"
import { DockerInstallPanel } from "./docker-install-panel"
import { DockerTile } from "./docker-tile"
import { PendingDockerInstall } from "./install-confirmation"
import { stepAt } from "./install-steps"

const R = "GET /api/v1/hosts/h1/resources/system/docker"
const NO_CHANGES = { "GET /api/v1/changes": { body: { changes: [] } } }
const sys = { id: "system", version: 1, enabled: true, available: true, reason: null, checkedAt: null }
const firewall = { ...sys, id: "firewall" }

test.each([
  [{ state: "absent" }, "Install Docker"],
  [{ state: "distro", conflicts: ["docker.io", "runc"] }, "docker.io"],
  [{ state: "docker-ce", version: "27.3", running: false }, "Daemon stopped"],
])("UX-8: %o shows %s", async (docker, text) => {
  stubFetch({ ...NO_CHANGES, [R]: { body: docker } })
  renderWithProviders(<DockerInstallPanel host={makeHost({ id: "h1", modules: [sys] })} reason="daemon not running" />)
  expect((await screen.findAllByText(text)).length).toBe(docker.state === "docker-ce" ? 2 : 1)
  if (docker.state === "distro") expect(screen.queryByRole("button", { name: "Install Docker" })).toBeNull()
})

test.each([
  ["admin", "Install Docker Engine from Docker's apt repository.", true],
  ["operate", "An admin can install Docker here.", false],
] as const)("without Docker the scope %s reads who can install it", async (hostScope, text, button) => {
  stubFetch({ ...NO_CHANGES, [R]: { body: { state: "absent" } } })
  renderWithProviders(<DockerInstallPanel host={makeHost({ id: "h1", modules: [sys] })} reason="docker absent" />, { hostScope })
  await screen.findByText(text)
  expect(screen.queryByRole("button", { name: "Install Docker" }) !== null).toBe(button)
})

test("UX-5: Install Docker sends the firewall flag and asks for the 15-minute window", async () => {
  const calls = stubFetch({
    ...NO_CHANGES,
    [R]: { body: { state: "absent" } },
    "GET /api/v1/hosts/h1/resources/firewall/status": { body: fwStatus() },
    "GET /api/v1/hosts/h1/resources/firewall/docker": { body: fwDocker({ available: false, backend: undefined }) },
    "POST /api/v1/actions/system.docker.install/v1/plan": { body: makePlan("system.docker.install", { hostId: "h1" }) },
    "POST /api/v1/actions/system.docker.install/v1/apply": { status: 202, body: makeChange("system.docker.install/v1", null, { state: "applying" }) },
  })
  renderWithProviders(<DockerInstallPanel host={makeHost({ id: "h1", modules: [sys, { id: "firewall", version: 1, enabled: true, available: true, reason: null, checkedAt: null }] })} reason="docker absent" />)
  await userEvent.click(await screen.findByRole("button", { name: "Install Docker" }))
  expect((calls.find((c) => c.path.endsWith("/plan"))?.body as { input: unknown }).input).toEqual({ hostId: "h1", firewallIntegration: true })
  await userEvent.click(await screen.findByRole("button", { name: "Apply" }))
  const apply = calls.find((c) => c.path.endsWith("/apply"))?.body as { confirmTimeoutSeconds?: number }
  expect(apply.confirmTimeoutSeconds).toBe(900)
})

test.each([
  ["the Docker page", <DockerInstallPanel key="panel" host={makeHost({ id: "h1", modules: [sys, firewall] })} reason="docker absent" />],
  ["the System page", <DockerTile key="tile" host={makeHost({ id: "h1", modules: [sys, firewall] })} />],
])("the install of %s keeps Docker on iptables unless the box is cleared", async (_, page) => {
  const docker = (backend: object | undefined) => ({ body: { ...fwDocker({ available: false }), backend } })
  const stubs = {
    ...NO_CHANGES,
    [R]: { body: { state: "absent" } },
    "GET /api/v1/hosts/h1/resources/firewall/status": { body: fwStatus() },
    "GET /api/v1/hosts/h1/resources/firewall/docker": docker(fwDocker().backend),
    "POST /api/v1/actions/system.docker.install/v1/plan": { body: makePlan("system.docker.install") },
  }
  const calls = stubFetch(stubs)
  const user = userEvent.setup()
  const inputs = () => calls.filter((c) => c.path.endsWith("/plan")).map((c) => (c.body as { input: unknown }).input)
  const install = async () => {
    const button = await screen.findByRole("button", { name: "Install Docker" })
    await waitFor(() => expect(button.hasAttribute("disabled")).toBe(false))
    await user.click(button)
    await screen.findByLabelText("Planned changes")
  }
  const { unmount } = renderWithProviders(page)
  await install()
  const box = screen.getByRole("checkbox", { name: "Keep Docker on iptables" })
  expect(inputs()).toEqual([{ hostId: "h1", firewallIntegration: true, pinBackend: true }])
  await user.click(box)
  await waitFor(() => expect(inputs()[1]).toEqual({ hostId: "h1", firewallIntegration: true }))
  expect(document.activeElement).toBe(box)
  unmount()

  // An older agent, which would refuse it.
  calls.length = 0
  stubFetch({ ...stubs, "GET /api/v1/hosts/h1/resources/firewall/docker": docker(undefined) })
  renderWithProviders(page)
  await install()
  expect(screen.queryByRole("checkbox")).toBeNull()
})

test("an install that the firewall refused for traffic it would stop can be tried again with that confirmed", async () => {
  const calls = stubFetch({
    ...NO_CHANGES,
    [R]: { body: { state: "absent" } },
    "GET /api/v1/hosts/h1/resources/firewall/status": { body: fwStatus() },
    "GET /api/v1/hosts/h1/resources/firewall/docker": { body: fwDocker({ available: false, backend: undefined }) },
    "POST /api/v1/actions/system.docker.install/v1/plan": { body: makePlan("system.docker.install") },
  })
  const message = "step firewall (firewall.docker.enable/v1 on host h1): firewall.manual_required: UFW's default for routed traffic changes to deny, and this traffic stops: from wg0 to eth0"
  const refused = { state: "undone", error: { code: "change.child_failed", message } }
  renderWithProviders(<DockerInstallPanel host={makeHost({ id: "h1", modules: [sys, firewall] })} reason="docker absent" lastInstall={refused} />)
  expect(await screen.findByText(message)).toBeTruthy()
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Retry" }))
  const inputs = () => calls.filter((c) => c.path.endsWith("/plan")).map((c) => (c.body as { input: unknown }).input)
  await waitFor(() => expect(inputs()).toEqual([{ hostId: "h1", firewallIntegration: true }]))
  await user.click(await screen.findByRole("checkbox", { name: "Let other forwarded traffic stop" }))
  await waitFor(() => expect(inputs()[1]).toEqual({ hostId: "h1", firewallIntegration: true, manual: true }))
})

const PAGES: [name: string, page: ReactElement][] = [
  ["the Docker page", <DockerInstallPanel key="panel" host={makeHost({ id: "h1", modules: [sys, firewall] })} reason="docker absent" />],
  ["the System page", <DockerTile key="tile" host={makeHost({ id: "h1", modules: [sys, firewall] })} />],
]

test.each(PAGES)("a failed read of Docker's backend stops the install of %s until it is read again", async (_, page) => {
  let fails = true
  stubFetch({
    ...NO_CHANGES,
    [R]: { body: { state: "absent" } },
    "GET /api/v1/hosts/h1/resources/firewall/status": { body: fwStatus() },
    "GET /api/v1/hosts/h1/resources/firewall/docker": () =>
      fails ? { status: 409, body: { type: "about:blank", title: "x", status: 409, detail: "the read failed", code: "internal" } } : { body: fwDocker({ available: false }) },
    "POST /api/v1/actions/system.docker.install/v1/plan": { body: makePlan("system.docker.install") },
  })
  const user = userEvent.setup()
  renderWithProviders(page)
  expect((await screen.findByRole("alert")).textContent).toContain("the read failed")
  const button = screen.queryByRole("button", { name: "Install Docker" })
  expect(button === null || button.hasAttribute("disabled")).toBe(true)
  fails = false
  await user.click(screen.getByRole("button", { name: "Retry" }))
  await waitFor(() => expect(screen.getByRole("button", { name: "Install Docker" }).hasAttribute("disabled")).toBe(false))
  await user.click(screen.getByRole("button", { name: "Install Docker" }))
  expect(await screen.findByRole("checkbox", { name: "Keep Docker on iptables" })).toBeTruthy()
})

test.each(PAGES)("an install of %s that could not keep Docker on iptables says why", async (_, page) => {
  const blocked = { ...fwDocker().backend!, pin: "blocked" as const, pinBlocked: "it starts with a byte order mark" }
  let docker = fwDocker({ available: false })
  const done = makeChange("system.docker.install/v1", null, { state: "confirmed" })
  stubFetch({
    ...NO_CHANGES,
    [R]: { body: { state: "absent" } },
    "GET /api/v1/changes/c1": { body: done },
    "GET /api/v1/hosts/h1/resources/firewall/status": { body: fwStatus() },
    "GET /api/v1/hosts/h1/resources/firewall/docker": () => ({ body: docker }),
    "POST /api/v1/actions/system.docker.install/v1/plan": { body: makePlan("system.docker.install") },
    "POST /api/v1/actions/system.docker.install/v1/apply": () => {
      docker = fwDocker({ backend: blocked })
      return { status: 202, body: done }
    },
  })
  const user = userEvent.setup()
  renderWithProviders(page)
  await waitFor(() => expect(screen.getByRole("button", { name: "Install Docker" }).hasAttribute("disabled")).toBe(false))
  await user.click(screen.getByRole("button", { name: "Install Docker" }))
  await waitFor(() => expect(screen.getByRole("button", { name: "Apply" }).hasAttribute("disabled")).toBe(false))
  await user.click(screen.getByRole("button", { name: "Apply" }))
  expect(await screen.findByText("Docker is not kept on iptables: it starts with a byte order mark.")).toBeTruthy()
  expect(screen.getByRole("link", { name: "Open the firewall" }).getAttribute("href")).toBe("/hosts/h1/firewall")
})

test("UX-8: a rolled-back install says so and offers install again; agent too old asks for an update", async () => {
  stubFetch({ ...NO_CHANGES, [R]: { body: { state: "absent" } } })
  const { unmount } = renderWithProviders(<DockerInstallPanel host={makeHost({ id: "h1", modules: [sys] })} reason="docker absent" lastInstall={{ state: "reverted" }} />)
  await screen.findByText("Install rolled back")
  screen.getByRole("button", { name: "Install Docker" })
  unmount()
  renderWithProviders(<DockerInstallPanel host={makeHost({ id: "h1", modules: [] })} reason="docker absent" />)
  screen.getByText("Agent update needed")
})

const step = (ordinal: number, action: string, state: string, error: { code: string; message: string } | null = null) => ({
  id: `s${ordinal}`, ordinal, host: "h1", action, state, attempt: 1, childChangeId: `k${ordinal}`, earlierChildChangeIds: null, childDeadline: null, error,
})
const ALL = ["check", "packages", "firewall", "confirm"].map((id) => ({ id }))

test.each([
  ["a running install", [step(0, "system.docker.check/v1", "read"), step(1, "system.docker.engine-install/v1", "applying")], false, "packages"],
  ["a finished check", [step(0, "system.docker.check/v1", "read"), step(1, "system.docker.engine-install/v1", "pending")], false, "packages"],
  ["a firewall refusal", [step(0, "system.docker.check/v1", "read"), step(1, "system.docker.engine-install/v1", "undone"), step(2, "firewall.docker.enable/v1", "undone", { code: "firewall.docker_refused", message: "UFW manages FORWARD" })], true, "firewall"],
  ["a failed package install", [step(0, "system.docker.check/v1", "read"), step(1, "system.docker.engine-install/v1", "undone"), step(2, "firewall.docker.enable/v1", "pending")], true, "packages"],
  ["no steps read yet", undefined, true, "check"],
])("UX-8: %s puts the stepper at its step", (_, steps, failed, want) => {
  expect(stepAt(ALL, steps, false, failed)).toBe(want)
})

const installStep = (ordinal: number, action: string, state: string, host = "h1") => ({
  id: `s${ordinal}`, ordinal, host, action: `${action}/v1`, state, attempt: 1, childChangeId: `k${ordinal}`, earlierChildChangeIds: null, childDeadline: null, error: null,
})
// After a reload the panel reads the host's own changes: the install's
// package step names the composite as its parent.
const afterReload = (state: string, host: string) => {
  const install = makeChange("system.docker.install", null, { id: "x9", state, updatedAt: new Date().toISOString() })
  const engineStep = makeChange("system.docker.engine-install", null, { id: "k1", hostId: host, parentChangeId: "x9" })
  return {
    [R]: { body: { state: "absent" } },
    "GET /api/v1/hosts/h1/resources/firewall/status": { body: fwStatus() },
    "GET /api/v1/changes": (call: FetchCall) => ({
      body: { changes: new URL(call.path, "http://localhost").searchParams.get("hostId") === host ? [makeChange("system.packages.install", null, { id: "k2", hostId: host }), engineStep] : [] },
    }),
    "GET /api/v1/changes/x9": { body: install },
    "GET /api/v1/changes/x9/steps": {
      body: { steps: [installStep(0, "system.docker.check", "read", ""), installStep(1, "system.docker.engine-install", "confirmed", host), installStep(2, "firewall.docker.enable", "applied", host)] },
    },
  }
}
const withFirewall = makeHost({ id: "h1", modules: [sys, { id: "firewall", version: 1, enabled: true, available: true, reason: null, checkedAt: null }] })

test("UX-8: after a reload the panel finds the host's install awaiting confirmation and offers Keep and Revert", async () => {
  const calls = stubFetch(afterReload("awaiting_confirmation", "h1"))
  renderWithProviders(<DockerInstallPanel host={withFirewall} reason="docker absent" />)
  await screen.findByTestId("state-awaitingConfirm")
  expect(calls.filter((c) => c.path.startsWith("/api/v1/changes?")).every((c) => c.path.includes("hostId=h1"))).toBe(true)
  screen.getByRole("button", { name: "Keep" })
  screen.getByRole("button", { name: "Revert" })
})

test("UX-8: after a reload a rollback within the day reads Install rolled back; another host's install is ignored", async () => {
  stubFetch(afterReload("reverted", "h1"))
  const { unmount } = renderWithProviders(<DockerInstallPanel host={withFirewall} reason="docker absent" />)
  await screen.findByText("Install rolled back")
  unmount()
  stubFetch(afterReload("awaiting_confirmation", "h2"))
  renderWithProviders(<DockerInstallPanel host={withFirewall} reason="docker absent" />)
  await screen.findByTestId("state-dockerAbsent")
  expect(screen.queryByRole("button", { name: "Keep" })).toBeNull()
})

test.each(["Keep", "Revert"])("%s takes the window of the Docker page away and gives the heading above its focus", async (name) => {
  const before = afterReload("awaiting_confirmation", "h1")
  const install = before["GET /api/v1/changes/x9"].body
  let state = install.state
  const end = () => {
    state = name === "Keep" ? "completed" : "reverted"
    return { body: { ...install, state } }
  }
  stubFetch({ ...before, "GET /api/v1/changes/x9": () => ({ body: { ...install, state } }), "POST /api/v1/changes/x9/confirm": end, "POST /api/v1/changes/x9/revert": end })
  renderWithProviders(<><h1>web-1</h1><PendingDockerInstall hostId="h1" /></>)
  const region = await screen.findByRole("region", { name: "Docker install awaiting confirmation" })
  within(region).getByRole("button", { name }).focus()
  await userEvent.setup().keyboard("{Enter}")
  await waitFor(() => expect(region.isConnected).toBe(false))
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("heading", { name: "web-1" })))
})

test("UX-5: the Docker page keeps an install's Keep and Revert once Docker is available", async () => {
  stubFetch(afterReload("awaiting_confirmation", "h1"))
  const { unmount } = renderWithProviders(<PendingDockerInstall hostId="h1" />)
  const region = within(await screen.findByRole("region", { name: "Docker install awaiting confirmation" }))
  region.getByRole("button", { name: "Keep" })
  unmount()
  stubFetch({ "GET /api/v1/changes": { body: { changes: [] } } })
  const { container } = renderWithProviders(<PendingDockerInstall hostId="h1" />)
  await new Promise((r) => setTimeout(r, 50))
  expect(container.querySelector("[data-testid='state-pendingInstall']")).toBeNull()
})
