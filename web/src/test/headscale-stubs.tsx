import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { expect, onTestFinished } from "vitest"
import * as fx from "@/modules/headscale/fixtures"
import HeadscaleGlobal from "@/modules/headscale/global"
import { renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "./utils"

type Op = "read" | "plan" | "apply"

export const WEB_1 = fx.hostIdOf("web-1")
export const onController = (action: string, op: Op = "read") => `POST /api/v1/actions/${action}/v1/${op}`
export const onHost = (action: string, op: Op = "read", host = "web-1") => `POST /api/v1/hosts/${fx.hostIdOf(host)}/actions/${action}/v1/${op}`
export const ok = (output: unknown): StubResponse => ({ body: { output } })

// showHeadscale opens a page of Headscale in a fleet whose server on web-1 is fine, but for the
// answers in own.
export function showHeadscale(path: string, own: Record<string, StubHandler> = {}) {
  const calls = stubFetch({
    [onController("core.host.list")]: ok({ hosts: fx.hosts }),
    [onController("npm.instance.list")]: ok(fx.instances),
    [onController("cloudflare.account.get")]: ok({ connected: true }),
    [onController("headscale.server.list")]: ok(fx.serverLists.one),
    [onController("headscale.server.check")]: ok(fx.servers.fine.server),
    [onController("headscale.host.list")]: ok(fx.hostLists.default),
    [onHost("headscale.server.status")]: ok(fx.servers.fine.status),
    [onHost("headscale.policy.get")]: ok(fx.policies.tags),
    [onHost("headscale.node.list")]: ok(fx.deviceLists.default),
    [onHost("headscale.user.list")]: ok(fx.userLists.default),
    [onHost("headscale.key.list")]: ok(fx.keyLists.default),
    ...own,
  })
  const page = renderWithProviders(
    <Routes>
      <Route path="/headscale/*" element={<HeadscaleGlobal />} />
    </Routes>,
    { path },
  )
  // A policy that is typed outlasts the page, and would the test.
  onTestFinished(() => page.client.clear())
  return { ...page, calls }
}

// WITHOUT are the answers of a fleet that has no server yet.
export const WITHOUT: Record<string, StubHandler> = {
  [onController("headscale.server.list")]: ok(fx.serverLists.empty),
  ...Object.fromEntries(["web-1", "web-2", "web-3", "web-4"].map((host) => [onHost("headscale.server.status", "read", host), ok(fx.empties.none)])),
}

export async function press(name: string | RegExp, role = "button") {
  await userEvent.setup().click(await screen.findByRole(role, { name }))
}

// type puts text at the end of a field, at once: letter by letter takes seconds on a busy machine.
export async function type(label: string, typed: string) {
  const user = userEvent.setup()
  await user.click(await screen.findByLabelText(label))
  await user.paste(typed)
}

export async function pick(field: string, option: string | RegExp) {
  await press(field, "combobox")
  await press(option, "option")
  // The list gives the focus back once it has closed.
  await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull())
}

export const field = (name: string) => screen.getByRole("combobox", { name })
