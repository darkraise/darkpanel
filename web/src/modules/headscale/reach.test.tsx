import { screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest"
import { ok, onController, onHost, pick, press, showHeadscale, type, WEB_1 } from "@/test/headscale-stubs"
import { makePlan, type StubHandler } from "@/test/utils"
import { behindOwn, deviceLists, headscaleNow, hostLists, servers } from "./fixtures"

// Darkpanel may reach hosts of the fleet only through the network that is changed here. Each
// form says which, before it is too late.

const HOSTS = onController("headscale.host.list")
const LAST = "Darkpanel last reached web-2 and web-3 through this network."
const CONTROLLER = "This host runs the controller."

const [, dbOne] = deviceLists.default.nodes
const devices = { nodes: [{ ...dbOne!, id: "9", name: "web-1", hostname: "web-1", online: true }, ...deviceLists.default.nodes], truncated: false }

const notes = (form: HTMLElement) => within(form).queryAllByRole("note").flatMap((n) => within(n).getAllByRole("listitem").map((l) => l.textContent))
const answered = (form: HTMLElement) => waitFor(() => expect(within(form).queryByText("Asking the hosts, up to 10 s")).toBeNull())

async function openFor(device: string, what: string, title: string, hosts: StubHandler) {
  showHeadscale(`/headscale/${WEB_1}/devices`, { [onHost("headscale.node.list")]: ok(devices), [HOSTS]: hosts })
  await press(`Actions for ${device}`)
  await press(what, "menuitem")
  const form = await screen.findByRole("dialog", { name: title })
  await answered(form)
  return form
}

describe("a device that leaves the network", () => {
  test.each([
    ["Sign out", "Sign out web-1", "If it still does, they go offline here until this host is signed in again."],
    ["Delete", "Delete web-1", "If it still does, they go offline here until enrolled again."],
    ["Expiry", "Expiry of web-1", "If it still does, they go offline here once this host has to sign in again."],
  ])("%s takes the hosts behind the controller's own host along", async (what, title, end) => {
    expect(notes(await openFor("web-1", what, title, ok(hostLists.hub)))).toEqual([CONTROLLER, LAST, end])
  })

  test.each([
    ["Sign out", "Sign out web-3", "If it still does, web-3 goes offline here until it is signed in again on the host itself."],
    ["Delete", "Delete web-3", "If it still does, web-3 goes offline here until it is signed in again on the host itself."],
    ["Expiry", "Expiry of web-3", "If it still does, web-3 goes offline here once it has to sign in again."],
  ])("%s takes another host alone", async (what, title, end) => {
    expect(notes(await openFor("web-3", what, title, ok(hostLists.hub)))).toEqual(["Darkpanel last reached web-3 through this network.", end])
  })

  test("one that never has to sign in again stays", async () => {
    const form = await openFor("web-3", "Expiry", "Expiry of web-3", ok(hostLists.hub))
    await pick("It has to sign in again", "Never")
    expect(notes(form)).toEqual([])
  })

  test.each([["did not list its devices", ok(hostLists.unread)], ["cannot be asked", { status: 500, body: { code: "internal", detail: "boom", status: 500 } }]])("nothing is ruled out while the server %s", async (_, hosts) => {
    const form = await openFor("web-3", "Delete", "Delete web-3", hosts)
    expect(notes(form)).toEqual(["Could not tell whether Darkpanel reaches this host through this network."])
  })

  test("a laptop takes nobody along", async () => {
    expect(notes(await openFor("laptop", "Delete", "Delete laptop", ok(hostLists.hub)))).toEqual([])
  })
})

describe("a server that is removed", () => {
  const END = "If it still does, they go offline here sooner or later."

  test("the last step says which hosts go with it", async () => {
    const own = behindOwn(servers.fine)
    showHeadscale(`/headscale/${WEB_1}`, { [onController("headscale.server.list")]: ok({ servers: [own.server] }), [onHost("headscale.server.status")]: ok(own.status), [HOSTS]: ok(hostLists.hub) })
    await press("Actions for hs.example.com")
    await press("Remove", "menuitem")
    const form = await screen.findByRole("dialog", { name: "Remove the server hs.example.com" })
    await answered(form)
    expect(notes(form)).toEqual([LAST, END])
  })

  test.each([
    ["which hosts go with it", hostLists.hub, [LAST, END]],
    ["that it cannot tell them all", hostLists.unread, ["Darkpanel last reached web-3 through this network.", "If it still does, web-3 goes offline here sooner or later.", "There may be more: the server's devices could not be listed."]],
    ["that it cannot tell", { hosts: [], unread: "the server did not answer in time" }, ["Could not tell which hosts Darkpanel reaches through this network."]],
    ["nothing where no host does", hostLists.empty, []],
  ])("so does the step before it, from which on no device reaches the server: %s", async (_, hosts, said) => {
    showHeadscale(`/headscale/${WEB_1}`, { [HOSTS]: ok(hosts), [onController("headscale.server.unpublish", "plan")]: { body: makePlan("headscale.server.unpublish") } })
    await press("Actions for hs.example.com")
    await press("Remove", "menuitem")
    const step = await screen.findByText("Step 1 of 2. No device reaches the server from then on.")
    await answered(screen.getByRole("dialog", { name: "Stop publishing hs.example.com" }))
    await waitFor(() => expect([...step.parentElement!.children].slice(1).map((p) => p.textContent)).toEqual(said))
  })
})

describe("a policy that is changed", () => {
  const SET = "headscale.policy.set"
  beforeEach(() => void vi.useFakeTimers({ now: Date.parse(headscaleNow), toFake: ["Date"] }))
  afterEach(() => void vi.useRealTimers())

  test("its review names a host that came through the network while it was typed", async () => {
    let hosts: unknown = hostLists.empty
    showHeadscale(`/headscale/${WEB_1}/policy`, { [HOSTS]: () => ok(hosts), [onHost(SET, "plan")]: { body: makePlan(SET, { hostId: WEB_1 }) } })
    await type("Access policy (HuJSON)", "// an hour of work")
    hosts = hostLists.linked
    vi.setSystemTime(Date.parse(headscaleNow) + 3_600_000)
    await press("Review changes")
    const review = await screen.findByRole("dialog", { name: "Change the policy of hs.example.com" })
    expect(within(review).getByText(`${LAST} A policy that blocks them can only be undone on those hosts.`)).toBeTruthy()
  })

  test("its review says that there may be more hosts than it can name", async () => {
    showHeadscale(`/headscale/${WEB_1}/policy`, { [HOSTS]: ok(hostLists.unread), [onHost(SET, "plan")]: { body: makePlan(SET, { hostId: WEB_1 }) } })
    await type("Access policy (HuJSON)", "// x")
    await press("Review changes")
    const said = "Darkpanel last reached web-3 through this network. A policy that blocks it can only be undone on that host. There may be more: the server's devices could not be listed."
    expect(await screen.findByText(said)).toBeTruthy()
  })
})
