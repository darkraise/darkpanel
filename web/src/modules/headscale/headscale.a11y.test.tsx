import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest"
import type { ChangeError } from "@/api/types"
import { expectNoAxeViolations, focusedName } from "@/test/a11y"
import { makeChange, makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import {
  behindOwn, certificateRefused, deployPlan, deviceLists, empties, headscaleNow, hostIdOf, hostLists, hosts, instances, joined, joinPlan, keyLists, loginRefused, policies, serverLists, servers, userLists, type Found,
} from "./fixtures"
import HeadscaleGlobal from "./global"
import { headscaleKey } from "./headscale"
import type { HostOptions, Policy } from "./types"

const ID = hostIdOf("web-1")
const onController = (action: string, op = "read") => `POST /api/v1/actions/${action}/v1/${op}`
const statusOf = (host: string) => `POST /api/v1/hosts/${hostIdOf(host)}/actions/headscale.server.status/v1/read`
const LIST = onController("headscale.server.list")
const HOSTS = onController("headscale.host.list")
const POLICY = `POST /api/v1/hosts/${ID}/actions/headscale.policy.get/v1/read`

const ok = (output: unknown): StubResponse => ({ body: { output } })
const hang: StubHandler = () => new Promise(() => {})
const broken: StubHandler = { status: 500, body: { code: "internal", detail: "boom", status: 500 } }

const WORST_MS = 60_000

function show(path: string, routes: Record<string, StubHandler>) {
  const calls = stubFetch({
    [onController("core.host.list")]: ok({ hosts }),
    [onController("npm.instance.list")]: ok(instances),
    [onController("cloudflare.account.get")]: ok({ connected: true }),
    [onController("headscale.server.check")]: ok(servers.fine.server),
    ...routes,
  })
  const page = renderWithProviders(
    <Routes>
      <Route path="/headscale/*" element={<HeadscaleGlobal />} />
    </Routes>,
    { path },
  )
  return { ...page, calls }
}

const text = (t: string | RegExp) => () => screen.findByText(t)
const loading = (name: string) => () => screen.findByRole("status", { name })
const rows = (n: number) => async () => expect((await screen.findByRole<HTMLTableElement>("table", { name: "Servers" })).rows).toHaveLength(n + 1)

async function press(name: string | RegExp, role = "button") {
  await userEvent.setup().click(await screen.findByRole(role, { name }))
}
const dialog = (name: string) => screen.findByRole("dialog", { name })
const type = async (label: string, typed: string) => userEvent.setup().type(await screen.findByLabelText(label), typed)
async function pick(field: string, option: string | RegExp) {
  await press(field, "combobox")
  await press(option, "option")
  // The list gives the focus back once it has closed.
  await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull())
}

describe("the list of servers", () => {
  test.each<[string, StubHandler, () => Promise<unknown>]>([
    ["loading", hang, loading("Loading the servers")],
    ["error", broken, text("Couldn't load the servers: boom")],
    ["empty", ok(serverLists.empty), text("No Headscale server")],
    ["host offline, server down, module off, Docker silent, and every other row", ok(serverLists.states), rows(serverLists.states.servers.length)],
    ["worst case", ok(serverLists.worst), rows(5)],
  ])("%s", async (_, list, shown) => {
    const { container } = show("/headscale", { [LIST]: list })
    await shown()
    await expectNoAxeViolations(container)
  })

  test("each row says how its server stands, and kept data has its own", async () => {
    show("/headscale", { [LIST]: ok(serverLists.states) })
    await rows(8)()
    const cells = screen.getAllByRole("row").slice(1).map((r) => within(r).getAllByRole("cell").slice(0, 5).map((c) => c.textContent))
    expect(cells).toEqual([
      ["db.example.com", "db-1", "Host offlinedb-1 is offline.", "5 of 7 online", "0.29.9"],
      ["edge.example.com", "edge-1", "StoppedThe server is stopped.", "—", "0.29.9"],
      ["mail.example.com", "mail-1", "Turned offHeadscale is turned off on mail-1.", "5 of 7 online", "0.29.9"],
      ["nas.example.com", "nas-1", "Docker does not answerDocker does not answer on this host.The Docker Engine does not answer.", "5 of 7 online", "0.29.9"],
      ["hs.example.comNot deployed by this controller", "web-1", "Running", "5 of 7 online", "0.29.80.29.9 available"],
      ["Data of old.example.com, kept", "web-2", "Kept data", "—", "—"],
      ["lab.example.com", "web-3", "Name does not resolvelab.example.com does not resolve.", "5 of 7 online", "0.29.9"],
      ["spare.example.com", "web-4", "Not publishedNot published: Nginx Proxy Manager has no proxy host for it.", "5 of 7 online", "0.29.9"],
    ])
  })
})

describe("the page of a server", () => {
  const page = (list: StubHandler, status: StubHandler) => show(`/headscale/${ID}`, { [LIST]: list, [statusOf("web-1")]: status })

  test.each<[string, StubHandler, StubHandler, () => Promise<unknown>]>([
    ["loading", hang, hang, loading("Loading the server")],
    ["error", broken, broken, text("Couldn't load the server: boom")],
    ["no server", ok(serverLists.empty), ok(empties.none), text("web-1 runs no Headscale server.")],
    ["just deployed, before the controller has looked", ok(serverLists.empty), ok(servers.fine.status), text("Name not checked yet")],
    ["its host does not answer now", ok(serverLists.one), broken, text("Couldn't load what the server says now: boom")],
  ])("%s", async (_, list, status, shown) => {
    const { container } = page(list, status)
    await shown()
    await expectNoAxeViolations(container)
  })

  test.each(Object.entries(servers).filter(([, { status }]) => status !== null))("%s", async (_, found) => {
    const { server, status } = behindOwn(found)
    const { container } = page(ok({ servers: [server] }), ok(status))
    await screen.findByRole("region", { name: "Your proxy" })
    await expectNoAxeViolations(container)
  })

  test.each([
    ["behind a proxy of the admin's", behindOwn(servers.fine), "Publish it through Nginx Proxy Manager, or remove it and deploy it again on its data."],
    ["published before", servers.fine, "Remove it, and deploy it again on its data."],
  ])("one %s that only its host tells of takes no host", async (_, { server, status }, how) => {
    const { container } = page(ok({ servers: [{ ...server, recorded: false }] }), ok(status))
    const note = await screen.findByRole("note", { name: "Not deployed by this controller" })
    expect(within(note).getAllByRole("listitem").map((l) => l.textContent)).toEqual(["This controller neither deployed nor published this server, so it adds no host to it.", how])
    expect(screen.queryByRole("button", { name: "Add host" })).toBeNull()
    expect(screen.getByRole("button", { name: "Add device" }).hasAttribute("disabled")).toBe(false)
    await expectNoAxeViolations(container)
  })

  test("before the controller has looked nobody knows whether it takes a host", async () => {
    page(ok(serverLists.empty), ok(servers.fine.status))
    await screen.findByText("Name not checked yet")
    expect(screen.getByRole("button", { name: "Add device" })).toBeTruthy()
    expect(screen.queryByRole("button", { name: "Add host" })).toBeNull()
    expect(screen.queryByRole("note", { name: "Not deployed by this controller" })).toBeNull()
  })

  test("a failed refresh keeps the last facts", async () => {
    let list: StubHandler = ok(serverLists.one)
    const { client } = page(() => list as StubResponse, ok(servers.fine.status))
    await screen.findByRole("heading", { level: 1, name: "hs.example.com" })
    list = broken
    await act(() => client.invalidateQueries({ queryKey: headscaleKey("servers") }))
    expect(screen.getByLabelText("Version: 0.29.9")).toBeTruthy()
  })
})

describe("the dialog that deploys a server", () => {
  const DEPLOY = "headscale.server.deploy"
  async function open(routes: Record<string, StubHandler> = {}) {
    const page = show("/headscale", { [LIST]: ok(serverLists.empty), [statusOf("web-1")]: ok(empties.none), [statusOf("web-2")]: ok(empties.none), [statusOf("web-3")]: ok(empties.none), ...routes })
    // The button stands elsewhere once the list is there.
    await screen.findByText("No Headscale server")
    await press("Deploy server")
    await waitFor(() => expect(screen.getByRole("combobox", { name: "Host" }).textContent).toBe("web-1"))
    return page
  }
  const sound = () => screen.findByRole("dialog", { name: "Deploy a Headscale server" }).then(expectNoAxeViolations)

  test("each host that cannot have one says why", async () => {
    await open()
    await press("Host", "combobox")
    const options = (await screen.findAllByRole("option")).map((o) => [o.textContent, o.getAttribute("aria-disabled")])
    expect(options).toEqual([
      ["db-1: Offline", "true"], ["mail-1: Turned off on this host", "true"], ["nas-1: Docker does not answer", "true"], ["old-1: Update its agent", "true"], ["web-1", null], ["web-2", null], ["web-3", null], ["web-4", null],
    ])
  })

  test.each([
    ["not deployed", "web-3", "Nginx Proxy Manager is not deployed on web-3."],
    ["not confirmed public", "web-2", "Nobody has confirmed that web-2 can be reached from the internet."],
  ])("Nginx Proxy Manager is %s", async (_, host, said) => {
    await open()
    await pick("Host", host)
    await screen.findByText(said)
    expect(screen.getByRole("link", { name: `Nginx Proxy Manager of ${host} in a new tab` }).getAttribute("href")).toBe(`/hosts/${hostIdOf(host)}/npm`)
    await sound()
    await pick("Publish through", "My own proxy on this host")
    expect(screen.queryByText(said)).toBeNull()
  })

  test("field errors, each at its field", async () => {
    const { calls } = await open()
    await press("Change the ending of device names", "checkbox")
    await userEvent.setup().clear(await screen.findByLabelText("Device names end in"))
    await press("Review change")
    await screen.findByText("Enter a lower-case DNS name, such as hs.example.com.")
    await screen.findByText("Enter a lower-case DNS name, such as tailnet.internal.")
    await waitFor(() => expect(focusedName()).toBe("Server name"))
    expect(calls.some((c) => c.path.endsWith("/plan"))).toBe(false)
    await sound()
  })

  test.each([
    ["fits", empties.kept, "", "Its devices come back without signing in again."],
    ["belongs to another server", empties.kept, "hs.example.com", "It belongs to the server old.example.com."],
    ["is of a newer release", empties.newer, "", "Headscale 0.31.0 wrote it, and this release of Darkpanel runs 0.29.9."],
    ["names no server", empties.unnamed, "", "It does not say whose data it holds."],
  ])("kept data that %s", async (_, status, name, note) => {
    await open({ [statusOf("web-1")]: ok(status) })
    const box = await screen.findByRole("checkbox", { name: /^Use the data of / })
    if (name !== "") await type("Server name", name)
    expect(document.getElementById(box.getAttribute("aria-describedby")!)!.textContent).toBe(note)
    expect(box.hasAttribute("disabled")).toBe(!note.startsWith("Its devices"))
    await sound()
  })

  // step is the change of the composite's step that failed.
  const failing = (action: string, state: string, error: ChangeError): Record<string, StubHandler> => {
    const change = makeChange(action, null, { class: "composite", state, error: { code: error.code, message: `step failed: ${error.message}` } })
    return {
      [onController(action, "apply")]: { status: 202, body: change },
      "GET /api/v1/changes/c1": { body: change },
      "GET /api/v1/changes/c1/steps": { body: { steps: [{ id: "cert", ordinal: 1, host: ID, action: "npm.certificate.request/v1", state: "undone", attempt: 1, childChangeId: "c2", earlierChildChangeIds: null, childDeadline: null, error: { code: error.code, message: "failed" } }] } },
      "GET /api/v1/changes/c2": { body: makeChange("npm.certificate.request", null, { id: "c2", state: "failed", error }) },
    }
  }
  const NOTHING_LEFT = "Nothing was left behind."

  // It ends reverted once the steps before were taken back, and failed when there was none.
  test.each([["reverted", true], ["failed", true], ["needs_repair", false]])("a certificate that is refused, and the change ends %s", async (state, undone) => {
    await open({ [onController(DEPLOY, "plan")]: { body: deployPlan }, ...failing(DEPLOY, state, { code: "npm.certificate_failed", message: certificateRefused }) })
    await type("Server name", "hs.example.com")
    await press("Review change")
    await press("Apply")
    const said = undone ? "Let's Encrypt did not issue a certificate for hs.example.com. Its DNS record must point at this host, and port 80 must be reachable from the internet." : certificateRefused
    expect((await screen.findByText(said)).closest("[role=alert]")).toBeTruthy()
    expect(screen.queryByText(NOTHING_LEFT) !== null).toBe(undone)
    await expectNoAxeViolations(await dialog("Deploy hs.example.com on web-1"))
    // The form comes back with what was typed.
    await userEvent.setup().keyboard("{Escape}")
    expect((await screen.findByLabelText<HTMLInputElement>("Server name")).value).toBe("hs.example.com")
  })

  test.each(["reverted", "failed"])("a host that does not join is as it was before, and the change ends %s", async (state) => {
    show(`/headscale/${ID}`, {
      [LIST]: ok(serverLists.one), [statusOf("web-1")]: ok(servers.fine.status), [HOSTS]: ok(hostLists.default), [POLICY]: ok(policies.first),
      [onController("headscale.host.join", "plan")]: { body: joinPlan }, ...failing("headscale.host.join", state, { code: "tailscale.login_failed", message: loginRefused }),
    })
    await press("Add host")
    await screen.findByRole("checkbox", { name: "tag:server" })
    await pick("Host", "web-2")
    await press("Review change")
    await press("Apply")
    expect((await screen.findByText("web-2 is as it was before.")).closest("[role=alert]")!.textContent).toContain("hs.example.com refused the connection")
    await expectNoAxeViolations(await dialog("Add web-2 to hs.example.com"))
  })
})

describe("the dialog that adds a host", () => {
  async function open(ask: StubHandler, routes: Record<string, StubHandler> = {}) {
    const page = show(`/headscale/${ID}`, { [LIST]: ok(serverLists.one), [statusOf("web-1")]: ok(servers.fine.status), [HOSTS]: ask, [POLICY]: ok(policies.tags), ...routes })
    await press("Add host")
    return page
  }

  test.each<[string, StubHandler, StubHandler, () => Promise<unknown>]>([
    ["loading", hang, hang, text("Asking the hosts, up to 10 s")],
    ["error", broken, broken, text("Couldn't load the hosts: boom")],
    ["no host can join", ok(hostLists.none), ok(policies.first), text("lab-2: Signed in to an earlier server of this name. Log it out on its Tailscale tab first.")],
    ["no host and no tag", ok(hostLists.empty), ok(policies.noTags), text("The policy names no tag. Add one to its tagOwners first.")],
    ["worst case", ok(hostLists.worst), ok(policies.worst), async () => expect(await screen.findAllByRole("checkbox")).toHaveLength(50)],
  ])("%s", async (_, ask, policy, shown) => {
    await open(ask, { [POLICY]: policy })
    await shown()
    await expectNoAxeViolations(await dialog("Add a host to hs.example.com"))
  }, WORST_MS)

  test("each host says why it cannot join, and those that can come first", async () => {
    await open(ok(hostLists.default))
    await press("Host", "combobox")
    const options = (await screen.findAllByRole("option")).map((o) => [o.textContent, o.getAttribute("aria-disabled")])
    const free = ["web-1", "web-2", "web-4", "edge-1"].map((name) => [name, null])
    const LOG_OUT = "Log it out on its Tailscale tab first."
    expect(options).toEqual([
      ...free,
      ["db-1: Offline", "true"], [`lab-1: In another network. ${LOG_OUT}`, "true"], [`lab-2: Signed in to an earlier server of this name. ${LOG_OUT}`, "true"], ["mail-1: Turned off on this host", "true"],
      ["old-1: Update its agent", "true"], ["web-3: In this network", "true"], ["web-5: Tailscale is still starting", "true"],
    ])
  })

  test("what to know of a host stands under it, and its tag is ticked", async () => {
    const { calls } = await open(ok(hostLists.default), { [onController("headscale.host.join", "plan")]: { status: 400, body: { code: "request.invalid_input", detail: "no", status: 400, errors: [{ path: "/tags/0", message: "the policy does not name tag:server" }] } } })
    const notes = () => within(screen.getByRole("dialog")).queryAllByRole("listitem").map((l) => l.textContent)
    await screen.findByRole("checkbox", { name: "tag:server", checked: true })
    await waitFor(() => expect(focusedName()).toBe("Host"))
    expect(notes()).toEqual([
      "Tailscale SSH is on: the policy of this network decides who gets a shell.", "This host runs the controller.", "Signing in here by Tailscale identity stops.", "So does Join the tailnet for new hosts.",
      "Upstream does not support a server that is a member of its own network.", "Routes, relays and names may misbehave on this host.",
    ])
    await pick("Host", "web-4")
    expect(notes()).toEqual([
      "Its Tailscale is older than 1.104.", "It loses its addresses when it restarts while the server is down.", "Its sign-in in another network has ended.", "Once it joins here, extending its key there no longer brings it back.",
    ])
    await pick("Host", "web-2")
    expect(notes()).toEqual([])
    await pick("Host", "edge-1")
    expect(screen.getByText("Tailscale will be installed first.")).toBeTruthy()
    await press("Review change")
    // A refused tag says so at its check box.
    await screen.findByText("the policy does not name tag:server")
    expect(calls.find((c) => c.path.endsWith("/plan"))!.body).toEqual({ input: { serverHostId: ID, hostId: hostIdOf("edge-1"), tags: ["tag:server"], install: true } })
    await waitFor(() => expect(focusedName()).toBe("tag:server"))
    await expectNoAxeViolations(screen.getByRole("dialog"))
  })

  test("one whose sign-in elsewhere had ended and that does not join is still signed out", async () => {
    const failed = makeChange("headscale.host.join", null, { class: "composite", state: "failed", error: { code: "tailscale.login_failed", message: `step failed: ${loginRefused}` } })
    await open(ok(hostLists.default), {
      [onController("headscale.host.join", "plan")]: { body: joinPlan }, [onController("headscale.host.join", "apply")]: { status: 202, body: failed },
      "GET /api/v1/changes/c1": { body: failed }, "GET /api/v1/changes/c1/steps": { body: { steps: [] } },
    })
    await screen.findByRole("checkbox", { name: "tag:server" })
    await pick("Host", "web-4")
    await press("Review change")
    await press("Apply")
    await screen.findByText("web-4 is still signed out.")
    expect(screen.queryByText("web-4 is as it was before.")).toBeNull()
  })

  test("the end stays in the dialog, and another host can be added", async () => {
    let after: HostOptions = hostLists.default
    const change = makeChange("headscale.host.join", joined, { class: "composite" })
    await open(() => ok(after), {
      [onController("headscale.host.join", "plan")]: { body: joinPlan }, [onController("headscale.host.join", "apply")]: { status: 202, body: { ...change, state: "applying", output: null } },
      "GET /api/v1/changes/c1": { body: change }, "GET /api/v1/changes/c1/steps": { body: { steps: [] } },
    })
    await screen.findByRole("checkbox", { name: "tag:server" })
    await pick("Host", "web-2")
    await press("Review change")
    await press("Apply")
    await screen.findByText("web-2 is in the network as web-2.tailnet.internal, 100.64.0.5.")
    await expectNoAxeViolations(await dialog("Add a host to hs.example.com"))
    after = { ...after, hosts: after.hosts.map((h) => (h.name === "web-2" ? { ...h, state: "joined" } : h)) }
    await press("Add another host")
    await press("Host", "combobox")
    await screen.findByRole("option", { name: "web-2: In this network" })
  })
})

describe("the lists of a server", () => {
  beforeEach(() => void vi.useFakeTimers({ now: Date.parse(headscaleNow), toFake: ["Date"] }))
  afterEach(() => void vi.useRealTimers())

  const table = (name: string, n: number) => async () => expect((await screen.findByRole<HTMLTableElement>("table", { name })).rows).toHaveLength(n + 1)
  const editor = (start: string) => async () => expect((await screen.findByLabelText<HTMLTextAreaElement>("Access policy (HuJSON)")).value.startsWith(start)).toBe(true)
  interface List {
    page: string
    action: string
    empty: [unknown, () => Promise<unknown>]
    some: [unknown, () => Promise<unknown>]
    worst: [unknown, () => Promise<unknown>]
    // What changes something there, which waits for the server.
    changes: string | RegExp
  }
  const LISTS: List[] = [
    { page: "devices", action: "headscale.node.list", empty: [deviceLists.empty, text("Add a host, a laptop or a phone.")], some: [deviceLists.default, table("Devices", 7)], worst: [deviceLists.worst, table("Devices", 100)], changes: /^Actions for / },
    { page: "users", action: "headscale.user.list", empty: [userLists.empty, text("Users own laptops and phones. Servers need none.")], some: [userLists.default, table("Users", 3)], worst: [userLists.worst, table("Users", 100)], changes: /^(New user|Delete .*)$/ },
    { page: "keys", action: "headscale.key.list", empty: [keyLists.empty, text("Adding a host makes its own key.")], some: [keyLists.default, table("Keys", 3)], worst: [keyLists.worst, table("Keys", 100)], changes: /^(Create key|Revoke .*)$/ },
    { page: "policy", action: "headscale.policy.get", empty: [policies.noTags, editor("{}")], some: [policies.first, editor("// Written by Darkpanel")], worst: [policies.long, editor("// Written by Darkpanel")], changes: "Review changes" },
  ]
  // hostsNow is the host list while web-1 is in this state.
  const hostsNow = (state: string) => ({
    hosts: hosts.map((h) => (h.id !== ID ? h : { ...h, online: state !== "offline", modules: h.modules.map((m) => (m.id === "headscale" ? { ...m, enabled: state !== "off" } : m)) })),
  })
  const at = ({ page, action }: List, { server, status }: Found, list: StubHandler, more: Record<string, StubHandler> = {}) =>
    show(`/headscale/${ID}/${page}`, {
      [LIST]: ok({ servers: [server] }), [statusOf("web-1")]: status === null ? broken : ok(status), [HOSTS]: ok(hostLists.default), [`POST /api/v1/hosts/${ID}/actions/${action}/v1/read`]: list, ...more,
    })

  describe.each(LISTS)("$page", (list) => {
    test.each<[string, StubHandler, () => Promise<unknown>]>([
      ["loading", hang, () => screen.findByRole("status", { name: new RegExp(`^Loading the ${list.page}$`) })],
      ["error", broken, text(`Couldn't load the ${list.page}: boom`)],
      ["empty", ok(list.empty[0]), list.empty[1]],
      ["worst case", ok(list.worst[0]), list.worst[1]],
    ])("%s", async (_, answer, shown) => {
      const { container } = at(list, servers.fine, answer)
      await shown()
      await expectNoAxeViolations(container)
    }, WORST_MS)

    test("the server is down: one alert with its button, and nothing is asked", async () => {
      const { container, calls } = at(list, servers.stopped, broken)
      const note = (await screen.findByText("The server is stopped.")).closest<HTMLElement>("[role=note]")!
      expect(within(note).getByRole("button", { name: "Start" })).toBeTruthy()
      expect(screen.getAllByRole("note")).toHaveLength(1)
      expect(calls.some((c) => c.path.includes(list.action))).toBe(false)
      await expectNoAxeViolations(container)
    })

    test.each([["offline", servers.offline, "web-1 is offline. Devices that are signed in go on."], ["off", servers.off, "Headscale is turned off on web-1. The server runs on, but Darkpanel does not look after it."]] as const)(
      "its host or module goes %s: the last facts stay, and nothing can be changed",
      async (state, later, said) => {
        let now: string = "fine"
        const { container, client } = at(list, servers.fine, ok(list.some[0]), {
          [onController("core.host.list")]: () => ok(hostsNow(now)),
          [LIST]: () => ok({ servers: [now === "fine" ? servers.fine.server : later.server] }),
        })
        await list.some[1]()
        now = state
        await act(() => client.invalidateQueries())
        await screen.findByText(said)
        await list.some[1]()
        expect(screen.getByText(/^As of /)).toBeTruthy()
        const buttons = screen.getAllByRole("button", { name: list.changes })
        expect(buttons.filter((b) => !b.hasAttribute("disabled"))).toEqual([])
        await expectNoAxeViolations(container)
      },
    )
  })

  test("a policy that is loaded anew reviews nothing of the text before it", async () => {
    let stored: Policy = policies.first
    let answer: (r: StubResponse) => void = () => {}
    const { client } = at(LISTS.find((l) => l.page === "policy")!, servers.fine, () => ok(stored), {
      [`POST /api/v1/hosts/${ID}/actions/headscale.policy.set/v1/plan`]: () => new Promise<StubResponse>((resolve) => (answer = resolve)),
    })
    await type("Access policy (HuJSON)", " ")
    await press("Review changes")
    stored = policies.changed
    await act(() => client.invalidateQueries({ queryKey: headscaleKey("policy") }))
    await press("Load it")
    await press("Discard")
    await act(async () => answer({ body: makePlan("headscale.policy.set", { hostId: ID }) }))
    expect(screen.getByLabelText<HTMLTextAreaElement>("Access policy (HuJSON)").value).toBe(policies.changed.text)
    expect(screen.queryByRole("dialog")).toBeNull()
  })
})
