import { act, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import type { Change, Scope } from "@/api/types"
import { refusedDeploys } from "@/modules/m12-fixtures"
import { makeHost, makePlan, memberSession, renderWithProviders, stubFetch } from "@/test/utils"
import { ChangeDialog } from "./change-dialog"

const deploy: Change = { ...refusedDeploys.default, hostId: "h1" }
const { error } = deploy
const step = { id: "deploy", ordinal: 1, host: "h1", action: "npm.instance.deploy/v1", state: "failed", attempt: 1, childChangeId: "child", earlierChildChangeIds: null, childDeadline: null, error }

// shown applies a change that ends as change, to a reader with scope on h1.
async function shown(change: Change, scope: Scope, enabled: boolean) {
  const calls = stubFetch({
    "POST /api/v1/actions/npm.setup/v1/apply": { body: change },
    [`GET /api/v1/changes/${change.id}`]: { body: change },
    [`GET /api/v1/changes/${change.id}/steps`]: { body: { steps: [step] } },
    "GET /api/v1/changes/child": { body: { ...deploy, id: "child" } },
    "POST /api/v1/actions/core.host.list/v1/read": {
      body: { output: { hosts: [makeHost({ scope, modules: [{ id: "docker", version: 1, enabled, available: true, reason: null, checkedAt: null }] })] } },
    },
  })
  const onOpenChange = vi.fn()
  renderWithProviders(<ChangeDialog open onOpenChange={onOpenChange} title="Set up" target={{ name: "npm.setup", version: 1 }} plan={makePlan("npm.setup")} />, { session: memberSession() })
  await userEvent.click(screen.getByRole("button", { name: "Apply" }))
  await screen.findByRole("alert")
  return { onOpenChange, hostsRead: () => calls.some((c) => c.path.includes("core.host.list")) }
}

test.each<[string, Partial<Change>]>([
  ["a change", {}],
  ["one that needs repair for it", { state: "needs_repair", error: { code: "core.needs_repair", message: "needs repair", cause: "docker.registry_refused" } }],
  ["a composite, on the host of its failed step", { hostId: null, class: "composite", error: { code: "core.child_failed", message: "step deploy failed" } }],
])("an admin comes from %s that a registry refused to the sign-ins, and the dialog closes", async (_, over) => {
  const { onOpenChange } = await shown({ ...deploy, ...over }, "admin", true)
  await userEvent.click(await screen.findByRole("link", { name: "Registry sign-ins" }))
  expect(screen.getByTestId("location").textContent).toBe("/hosts/h1/docker?tab=registries")
  expect(onOpenChange).toHaveBeenCalledWith(false)
})

test.each<[string, Scope, boolean]>([
  ["an operator", "operate", true],
  ["an admin of a host whose Docker module is off", "admin", false],
])("%s gets no link", async (_, scope, enabled) => {
  const { hostsRead } = await shown(deploy, scope, enabled)
  await waitFor(() => expect(hostsRead()).toBe(true))
  await act(() => new Promise((done) => setTimeout(done, 20)))
  expect(screen.queryByRole("link", { name: "Registry sign-ins" })).toBeNull()
})

test("a change that failed for another reason reads no hosts", async () => {
  const { hostsRead } = await shown({ ...deploy, error: { code: "docker.compose_unavailable", message: "the docker compose up command of project shop failed" } }, "admin", true)
  expect([screen.queryByRole("link", { name: "Registry sign-ins" }), hostsRead()]).toEqual([null, false])
})
