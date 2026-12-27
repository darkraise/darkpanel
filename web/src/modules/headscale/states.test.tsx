import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { afterEach, describe, expect, test } from "vitest"
import type { Host } from "@/api/types"
import { makeChange, makePlan, renderWithProviders, stubFetch, type FetchCall, type StubHandler } from "@/test/utils"
import { behindOwn, hostIdOf, hostLists, hosts, policies, servers, type Found } from "./fixtures"
import HeadscaleGlobal from "./global"

const ID = hostIdOf("web-1")
const onController = (action: string, op = "read") => `POST /api/v1/actions/${action}/v1/${op}`
const onHost = (action: string, op = "read") => `POST /api/v1/hosts/${ID}/actions/${action}/v1/${op}`
const refused: StubHandler = { status: 409, body: { code: "module.unavailable", detail: "the module is unavailable", status: 409 } }

// hostNow is web-1 as the host list has it while its server is in this state.
function hostNow(state: string): Host {
  const web1 = hosts.find((h) => h.id === ID)!
  const module = state === "off" ? { enabled: false } : state === "docker" ? { available: false, reason: "the Docker Engine does not answer" } : {}
  return { ...web1, online: state !== "offline", modules: web1.modules.map((m) => (m.id === "headscale" ? { ...m, ...module } : m)) }
}

function show(state: keyof typeof servers, { server, status }: Found, more: Record<string, StubHandler> = {}): FetchCall[] {
  const calls = stubFetch({
    [onController("core.host.list")]: { body: { output: { hosts: [hostNow(state)] } } },
    [onController("headscale.server.list")]: { body: { output: { servers: [server] } } },
    [onController("headscale.server.check")]: { body: { output: server } },
    [onController("cloudflare.account.get")]: { body: { output: { connected: true } } },
    [onHost("headscale.server.status")]: status === null ? refused : { body: { output: status } },
    [onHost("headscale.policy.get")]: { body: { output: policies.first } },
    [onController("headscale.host.list")]: { body: { output: hostLists.empty } },
    ...more,
  })
  renderWithProviders(
    <>
      <Routes>
        <Route path="/headscale/*" element={<HeadscaleGlobal />} />
      </Routes>
      <Toaster />
    </>,
    { path: `/headscale/${ID}` },
  )
  return calls
}

afterEach(() => void toast.dismiss())

// What a state shows: its pill, its words, and its buttons and links in order. own is what is
// other behind a proxy of the admin's.
interface Shown {
  pill: string
  said: string
  // Why, as the server, its host or the controller told it.
  why?: string
  offers: string[]
  own?: Partial<Omit<Shown, "own">>
}

const START = ["Start"]
const RECORDS = ["DNS records", "Check now"]
const LINE = "Devices that restart while this server is down lose their addresses."

const STATES: Record<Exclude<keyof typeof servers, "fine" | "updateAvailable">, Shown> = {
  offline: { pill: "Host offline", said: "web-1 is offline. Devices that are signed in go on.", offers: [] },
  off: { pill: "Turned off", said: "Headscale is turned off on web-1. The server runs on, but Darkpanel does not look after it.", offers: ["Enable"] },
  docker: { pill: "Docker does not answer", said: "Docker does not answer on this host.", offers: ["Docker of web-1"] },
  creating: { pill: "Being set up", said: "The server is being set up.", offers: [] },
  updating: { pill: "Updating", said: "The server is being updated.", offers: [] },
  backup: { pill: "Stopped for a backup", said: "Stopped for a backup. It starts again by itself.", offers: [] },
  restore: { pill: "Stopped for a restore", said: "Stopped for a restore. It starts again by itself.", offers: [] },
  stopped: { pill: "Stopped", said: "The server is stopped.", offers: START },
  restarting: { pill: "Fails to start", said: "The server fails to start.", why: "initialize derp map: no DERPMap regions found, headscale requires at least one", offers: START },
  containerGone: { pill: "Container gone", said: "The container is gone. The data is still there.", offers: START },
  dataGone: { pill: "Data gone", said: "The data is gone. Every device must be signed in again, unless you restore a backup.", offers: ["Docker of web-1", "Backups of web-1", "Start", "Remove"] },
  silent: { pill: "Does not answer", said: "The server runs, but does not answer on its host.", offers: ["Restart"] },
  keyRefused: { pill: "Key not accepted", said: "Reading the server failed: its key is not accepted. Darkpanel renews it by itself.", offers: ["Renew key"] },
  neitherKey: { pill: "Key not accepted", said: "Reading the server failed: its key is not accepted. Darkpanel renews it by itself.", why: "Another change is under way on web-1.", offers: ["Renew key"] },
  notRenewed: { pill: "Running", said: "The API key was not renewed.", why: "The host did not answer in time.", offers: ["Renew key"] },
  olderKey: { pill: "Running", said: "An older API key could not be deleted. Darkpanel tries again by itself.", why: "The server did not answer in time.", offers: ["Delete it now"] },
  notRead: { pill: "Running", said: "The controller could not read this server the last time.", why: "web-1 did not answer in time.", offers: ["Check now"] },
  halfRead: { pill: "Running", said: "The server runs, but could not be read in full.", why: "The server did not answer in time.", offers: ["Check now"] },
  otherConfig: {
    pill: "Running", said: "The server runs with other relays or settings than Darkpanel gave it, such as those of a restored backup. A restart puts that right.", offers: ["Restart"],
  },
  lineMissing: { pill: "Running", said: LINE, offers: ["Add the line"] },
  relayChanged: { pill: "Running", said: "Relay edge-1 changed. Devices refuse it until the list is updated.", offers: ["Update the relay list"] },
  relayGone: { pill: "Running", said: "Relay edge-1 no longer exists. Take it out of the list.", offers: ["Update the relay list"] },
  unknown: { pill: "Name not checked yet", said: "Nobody has checked yet what hs.example.com leads to.", offers: ["Check now"] },
  dns: { pill: "Name does not resolve", said: "hs.example.com does not resolve. Add a DNS record that points at web-1.", offers: RECORDS },
  unreachable: { pill: "Nothing answers", said: "Nothing answers at hs.example.com on port 443.", offers: RECORDS },
  expired: { pill: "Certificate not valid", said: "The certificate of hs.example.com expired on 3 Dec 2026.", offers: ["Certificates of web-1", "Check now"], own: { offers: ["Check now"] } },
  otherName: { pill: "Certificate not valid", said: "The certificate of hs.example.com is for another name.", offers: ["Certificates of web-1", "Check now"], own: { offers: ["Check now"] } },
  untrusted: { pill: "Certificate not valid", said: "The certificate of hs.example.com is not trusted.", offers: ["Certificates of web-1", "Check now"], own: { offers: ["Check now"] } },
  websocketsOff: {
    pill: "WebSockets are off", said: "WebSockets are off on its proxy host. No device can sign in.", offers: ["Turn on WebSockets", "Check now"],
    own: { pill: "Upgrade header lost", said: "Your proxy does not pass the Upgrade header. No device can sign in.", offers: ["What your proxy must forward", "Check now"] },
  },
  badGateway: { pill: "Proxy does not reach it", said: "The proxy answers but does not reach Headscale.", offers: ["Check now"], own: { offers: ["What your proxy must forward", "Check now"] } },
  otherProgram: { pill: "Another program answers", said: "Another program answers at hs.example.com.", offers: RECORDS },
  otherServer: { pill: "Another server answers", said: "Another Headscale server answers at hs.example.com. Point its DNS record at web-1.", offers: RECORDS },
  cloudflare: { pill: "Behind Cloudflare", said: "Cloudflare's proxy is in between. Set the DNS record to DNS only.", offers: RECORDS },
  unpublished: { pill: "Not published", said: "Not published: Nginx Proxy Manager has no proxy host for it.", offers: ["Publish", "Check now"] },
  proxyHostOff: { pill: "Proxy host turned off", said: "Its proxy host is turned off in Nginx Proxy Manager. Turn it on there.", offers: ["Nginx Proxy Manager of web-1", "Check now"] },
}

type State = keyof typeof STATES
const each = Object.keys(STATES) as State[]

async function expectShown(shown: Shown) {
  const words = await screen.findByText(shown.said)
  const note = within(words.closest<HTMLElement>("[role=note]")!)
  // The account is read after the page is there.
  await waitFor(() => expect([...note.queryAllByRole("button"), ...note.queryAllByRole("link")].map((b) => b.textContent).sort()).toEqual([...shown.offers].sort()))
  if (shown.why !== undefined) expect(note.getByText(shown.why)).toBeTruthy()
  expect(screen.getByText(shown.pill)).toBeTruthy()
  expect(screen.getAllByRole("note")).toHaveLength(1)
}

describe("each state shows its words and its button", () => {
  test.each(each)("%s, through Nginx Proxy Manager", async (state) => {
    show(state, servers[state])
    await expectShown(STATES[state])
    expect(screen.queryByRole("region", { name: "Your proxy" })).toBeNull()
  })

  // Nginx Proxy Manager can miss a proxy host only where it is to have one.
  test.each(each.filter((s) => servers[s].server.public.state !== "unpublished"))("%s, through a proxy of the admin's own", async (state) => {
    show(state, behindOwn(servers[state]))
    const { own, ...both } = STATES[state]
    await expectShown({ ...both, ...own })
    expect(within(screen.getByRole("region", { name: "Your proxy" })).getByText("Forward https://hs.example.com to http://172.31.254.242:8080 over HTTP/1.1.")).toBeTruthy()
  })
})

test("a key that is not renewed says so beside its last day", async () => {
  show("notRenewed", servers.notRenewed)
  expect(await screen.findByLabelText("API key, renewed by itself: until Dec 28, 2026, not renewed")).toBeTruthy()
})

test("an older key that is left is deleted without another one", async () => {
  const calls = show("olderKey", servers.olderKey, { [onHost("headscale.apikey.renew", "plan")]: { body: makePlan("headscale.apikey.renew", { hostId: ID }) } })
  await userEvent.setup().click(await screen.findByRole("button", { name: "Delete it now" }))
  await screen.findByRole("dialog", { name: "Delete the older API key of hs.example.com" })
  await waitFor(() => expect(calls.find((c) => c.path.endsWith("headscale.apikey.renew/v1/plan"))?.body).toEqual({ input: {} }))
  expect(screen.getByLabelText("API key, renewed by itself: until Mar 21, 2027")).toBeTruthy()
})

test("a server in whose state several things are wrong offers one check of them all", async () => {
  const { server, status } = servers.dns
  show("dns", { server: { ...server, error: "web-1 did not answer in time" }, status: { ...status!, lastError: "the server did not answer in time" } })
  await screen.findByText("The server runs, but could not be read in full.")
  expect(screen.getByText("The controller could not read this server the last time.")).toBeTruthy()
  expect(screen.getAllByRole("note")).toHaveLength(3)
  expect(screen.getAllByRole("button", { name: "Check now" })).toHaveLength(1)
})

test.each([
  ["the host does not answer", { body: { output: { ...servers.dns.server, error: "web-1 did not answer in time" } } }, "web-1 did not answer in time."],
  ["the check itself fails", { status: 503, body: { code: "internal", detail: "the controller is stopping", status: 503 } }, "the controller is stopping"],
])("a check that finds nothing out says why: %s", async (_, checked, why) => {
  show("dns", servers.dns, { [onController("headscale.server.check")]: checked })
  await userEvent.setup().click(await screen.findByRole("button", { name: "Check now" }))
  await waitFor(() => expect(document.querySelector(".dr-toast-title")?.textContent).toBe("The server could not be read"))
  expect(screen.getAllByText(why).length).toBeGreaterThan(0)
})

test("a server whose host cannot change it shows the last facts, with their time, and changes nothing", async () => {
  show("offline", servers.offline)
  await screen.findByText(/^As of /)
  expect(screen.getByLabelText("Devices: 5 of 7 online")).toBeTruthy()
  for (const name of ["Add host", "Actions for hs.example.com"]) expect(screen.getByRole("button", { name }).hasAttribute("disabled"), name).toBe(true)
})

const LAST = "headscale.server.remove"
const FIRST = "headscale.server.unpublish"
const change = (action: string) => makeChange(action, null, { hostId: action === LAST ? ID : null })

test.each([
  ["Nginx Proxy Manager", servers.fine, [`Stop publishing hs.example.com`, "Remove the server hs.example.com"]],
  ["a proxy of the admin's own", behindOwn(servers.fine), ["Remove the server hs.example.com"]],
] as const)("Remove behind %s", async (_, found, titles) => {
  const calls = show("fine", found, {
    [onController(FIRST, "plan")]: { body: makePlan(FIRST) },
    [onController(FIRST, "apply")]: { body: change(FIRST) },
    [onHost(LAST, "plan")]: { body: makePlan(LAST, { hostId: ID, confirmation: "hs.example.com" }) },
    [onHost(LAST, "apply")]: { body: change(LAST) },
    "GET /api/v1/changes/c1": { body: change(FIRST) },
  })
  const user = userEvent.setup()
  const press = async (name: string, role = "button") => user.click(await screen.findByRole(role, { name }))
  const steps = titles.length
  await press("Actions for hs.example.com")
  await press("Remove", "menuitem")
  if (steps === 2) {
    const first = await screen.findByRole("dialog", { name: titles[0] })
    expect(within(first).getByText(/^Step 1 of 2\./)).toBeTruthy()
    await press("Stop publishing")
  }
  const last = titles[steps - 1]!
  const form = await screen.findByRole("dialog", { name: last })
  expect(within(form).getByText(`${steps === 2 ? "Step 2 of 2. " : ""}Its devices lose their network.`)).toBeTruthy()
  await user.click(within(form).getByRole("checkbox", { name: "Also delete the data" }))
  await press("Review change")
  await user.type(await screen.findByLabelText("Type hs.example.com to confirm"), "hs.example.com")
  await press("Remove")
  expect(await screen.findByRole("heading", { level: 1, name: "Headscale" })).toBeTruthy()

  const made = calls.filter((c) => /\/(plan|apply)$/.test(c.path)).map((c) => `${/actions\/([^/]+)/.exec(c.path)![1]} ${c.path.split("/").pop()}`)
  const both = (action: string) => [`${action} plan`, `${action} apply`]
  expect(made).toEqual(steps === 2 ? [...both(FIRST), ...both(LAST)] : both(LAST))
  expect(calls.find((c) => c.path.endsWith(`${LAST}/v1/plan`))!.body).toEqual({ input: { deleteData: true } })
  // The controller is asked to look again after each change.
  await waitFor(() => expect(calls.filter((c) => c.path.includes("headscale.server.check"))).toHaveLength(steps))
})
