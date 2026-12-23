import { act, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test } from "vitest"
import { focusedName } from "@/test/a11y"
import { field, ok, onController, onHost, pick, press, showHeadscale, type, WEB_1, WITHOUT } from "@/test/headscale-stubs"
import { makePlan, type FetchCall } from "@/test/utils"
import { deployPlan, derpServers, hostIdOf, hostLists, hosts, instances, joinPlan, serverLists, userLists } from "./fixtures"
import { headscaleKey } from "./headscale"
import type { HostOptions, Users } from "./types"

// Somebody fills in a form while the fleet goes on. What they chose is what the change is about,
// or the form says why that cannot be.

const sent = (calls: FetchCall[]) => calls.filter((c) => c.path.endsWith("/plan")).map((c) => (c.body as { input: Record<string, unknown> }).input)

describe("the host to deploy on", () => {
  const DEPLOY = { [onController("headscale.server.deploy", "plan")]: { body: deployPlan } }

  async function open(own: Parameters<typeof showHeadscale>[1] = {}) {
    const page = showHeadscale("/headscale", { ...WITHOUT, ...DEPLOY, ...own })
    await screen.findByText("No Headscale server")
    await press("Deploy server")
    await waitFor(() => expect(field("Host").textContent).toBe("web-1"))
    return page
  }

  test("stays when it goes offline, says so, and can be changed", async () => {
    let now = hosts
    const { client, calls } = await open({ [onController("core.host.list")]: () => ok({ hosts: now }) })
    await pick("Host", "web-4")
    await type("Server name", "hs.example.com")
    await pick("Publish through", "My own proxy on this host")
    now = hosts.map((h) => (h.name === "web-4" ? { ...h, online: false } : h))
    await act(() => client.invalidateQueries({ queryKey: ["hosts"] }))
    expect(await screen.findByText("web-4: Offline")).toBeTruthy()
    expect(field("Host").textContent).toContain("web-4")
    await press("Review change")
    await waitFor(() => expect(focusedName()).toBe("Host"))
    await pick("Host", "web-1")
    expect(screen.queryByText("web-4: Offline")).toBeNull()
    await press("Review change")
    // The review names the host, which nothing else in it does.
    expect(await screen.findByRole("dialog", { name: "Deploy hs.example.com on web-1" })).toBeTruthy()
    expect(sent(calls)).toEqual([{ hostId: WEB_1, domain: "hs.example.com", proxy: "own" }])
  })

  test("is not the one that was proposed before the servers were known", async () => {
    let told: (() => void) | undefined
    const first = new Promise<void>((resolve) => (told = resolve))
    showHeadscale("/headscale", { ...WITHOUT, [onController("headscale.server.list")]: () => first.then(() => ok(serverLists.one)) })
    await press("Deploy server")
    await screen.findByRole("dialog", { name: "Deploy a Headscale server" })
    await act(async () => told!())
    await waitFor(() => expect(field("Host").textContent).toBe("web-2"))
  })

  test("the pages that the form names open beside it, and what was mended there counts on the way back", async () => {
    let found = instances
    await open({ [onController("npm.instance.list")]: () => ok(found) })
    await pick("Host", "web-3")
    for (const name of ["DNS records in a new tab", "Nginx Proxy Manager of web-3 in a new tab"]) expect((await screen.findByRole("link", { name })).getAttribute("target"), name).toBe("_blank")
    const why = "Nginx Proxy Manager is not deployed on web-3."
    expect(screen.getByText(why)).toBeTruthy()
    const [onWeb1] = instances.instances
    found = { ...instances, instances: instances.instances.map((i) => (i.hostName === "web-3" ? { ...i, status: onWeb1!.status } : i)) }
    act(() => void window.dispatchEvent(new Event("visibilitychange")))
    await waitFor(() => expect(screen.queryByText(why)).toBeNull())
  })
})

describe("the host to add", () => {
  const JOIN = { [onController("headscale.host.join", "plan")]: { body: joinPlan } }
  // What the event stream does when it comes back after it was cut off.
  const reset = (q: { queryKey: readonly unknown[] }) => q.queryKey[0] !== "plan"
  const without = (state: "offline" | "gone"): HostOptions => ({
    ...hostLists.default,
    hosts: hostLists.default.hosts.flatMap((h) => (h.name !== "web-4" ? [h] : state === "gone" ? [] : [{ ...h, state, notes: [] }])),
  })

  test.each([["offline", "web-4: Offline"], ["gone", "This host is gone. Choose another one."]] as const)("stays when it is %s, says so, and can be changed", async (state, said) => {
    let answer: HostOptions = hostLists.default
    const { client, calls } = showHeadscale(`/headscale/${WEB_1}`, { ...JOIN, [onController("headscale.host.list")]: () => ok(answer) })
    await press("Add host")
    await screen.findByRole("checkbox", { name: "tag:server" })
    await pick("Host", "web-4")
    answer = without(state)
    await act(() => client.invalidateQueries({ predicate: reset }))
    expect(await screen.findByText(said)).toBeTruthy()
    await press("Review change")
    expect(sent(calls)).toEqual([])
    await pick("Host", "web-2")
    expect(screen.queryByText(said)).toBeNull()
    await press("Review change")
    expect(await screen.findByRole("dialog", { name: "Add web-2 to hs.example.com" })).toBeTruthy()
    expect(sent(calls)).toEqual([{ serverHostId: WEB_1, hostId: hostIdOf("web-2"), tags: ["tag:server"] }])
  })

  test("nobody who moved on loses the focus once the hosts have answered", async () => {
    let answered: ((of: ReturnType<typeof ok>) => void) | undefined
    showHeadscale(`/headscale/${WEB_1}`, { [onController("headscale.host.list")]: () => new Promise((resolve) => (answered = resolve)) })
    await press("Add host")
    const box = await screen.findByRole("checkbox", { name: "tag:web" })
    await userEvent.setup().click(box)
    await act(async () => answered!(ok(hostLists.default)))
    await waitFor(() => expect(field("Host").textContent).toBe("web-1"))
    expect(focusedName()).toBe("tag:web")
  })
})

test("a relay that was made beside the form is offered on the way back", async () => {
  let found: typeof derpServers = { ...derpServers, servers: [] }
  showHeadscale(`/headscale/${WEB_1}`, { [onController("derp.server.list")]: () => ok(found) })
  await press("Actions for hs.example.com")
  await press("Relays", "menuitem")
  expect((await screen.findByRole("link", { name: "DERP servers in a new tab" })).getAttribute("target")).toBe("_blank")
  found = derpServers
  act(() => void window.dispatchEvent(new Event("visibilitychange")))
  expect(await screen.findByRole("checkbox", { name: "edge-1" })).toBeTruthy()
})

describe("whose device or key it is", () => {
  const REGISTER = "headscale.node.register"
  const CREATE = "headscale.key.create"
  const [alice, bob] = userLists.default.users
  const plans = Object.fromEntries([REGISTER, CREATE].map((action) => [onHost(action, "plan"), { body: makePlan(action, { hostId: WEB_1 }) }]))
  const users = (...of: Users["users"]): Users => ({ users: of, truncated: false })

  test("a user whom somebody else adds does not get the device of the one being typed", async () => {
    let list = users()
    const { client, calls } = showHeadscale(`/headscale/${WEB_1}`, { ...plans, [onHost("headscale.user.list")]: () => ok(list) })
    await press("Add device")
    await type("Paste the link or the code it shows", "hskey-authreq-abcdefghijklmnopqrstuvwx")
    await type("Name of the new user", "dora")
    list = users(alice!)
    await act(() => client.invalidateQueries({ queryKey: headscaleKey("users") }))
    await press("Review change")
    await waitFor(() => expect(sent(calls)).toEqual([{ code: "hskey-authreq-abcdefghijklmnopqrstuvwx", user: "dora", createUser: true }]))
  })

  test.each([
    ["device", "", "Add device", "Whose device is it?"],
    ["key", "/keys", "Create key", "User"],
  ])("a user who is deleted meanwhile hands the %s to nobody else", async (what, page, button, name) => {
    let list = users(alice!, bob!)
    const { client, calls } = showHeadscale(`/headscale/${WEB_1}${page}`, { ...plans, [onHost("headscale.user.list")]: () => ok(list) })
    await press(button)
    if (what === "key") await pick("For", "A person's device")
    else await type("Paste the link or the code it shows", "hskey-authreq-abcdefghijklmnopqrstuvwx")
    await pick(name, "bob")
    list = users(alice!)
    await act(() => client.invalidateQueries({ queryKey: headscaleKey("users") }))
    expect(await screen.findByText("bob is no longer a user.")).toBeTruthy()
    await press("Review change")
    await waitFor(() => expect(focusedName()).toBe(name))
    expect(sent(calls)).toEqual([])
    await pick(name, "alice")
    await press("Review change")
    await waitFor(() => expect(sent(calls)).toMatchObject([{ user: "alice" }]))
  })
})
