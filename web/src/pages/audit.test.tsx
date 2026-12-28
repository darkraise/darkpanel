import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import type { AuditEntry } from "@/api/types"
import { formatDay } from "@/lib/format"
import { choose, makeHost, memberSession, noHostYet, renderWithProviders, stubFetch, type FetchCall } from "@/test/utils"
import { AuditPage } from "./audit"

// A day has its year once that is over.
const OCT_19 = formatDay("2026-10-19T12:00:00Z")
const OCT_20 = formatDay("2026-10-20T12:00:00Z")

const AUDIT = "POST /api/v1/actions/core.audit.list/v1/read"

function entry(id: string, action: string, extra: Partial<AuditEntry> = {}): AuditEntry {
  return {
    id, at: "2026-10-19T12:00:00Z", actor: "user:u1", hostId: null, action, version: 1, phase: "apply",
    changeId: null, input: {}, result: "ok", errorCode: null, source: "127.0.0.1", ...extra,
  }
}

function pages(call: FetchCall) {
  const input = (call.body as { input: { before?: string } }).input
  return input.before === undefined
    ? { body: { output: { entries: [entry("a2", "core.token.create", { hostId: "h1", changeId: "c2" })], nextBefore: "a2" } } }
    : { body: { output: { entries: [entry("a1", "core.auth.login", { result: "error", errorCode: "auth.invalid_credentials" })], nextBefore: null } } }
}

test("lists entries newest first and loads older ones by nextBefore", async () => {
  const calls = stubFetch({ [AUDIT]: pages })
  renderWithProviders(<AuditPage />)
  expect((await screen.findByText("Create an API token")).textContent).toBe("Create an API token")
  expect(screen.getByText("h1").textContent).toBe("h1")
  expect(screen.getByRole("link", { name: "Create an API token" }).getAttribute("href")).toBe("/changes/c2")
  const reads = () => calls.filter((c) => c.path.includes("core.audit.list"))
  expect(reads()[0]?.body).toEqual({ input: { limit: 50 } })

  await userEvent.setup().click(screen.getByRole("button", { name: "Load older entries" }))
  expect((await screen.findByText("Sign in")).textContent).toBe("Sign in")
  expect(screen.getByText("auth.invalid_credentials").textContent).toBe("auth.invalid_credentials")
  expect(screen.getByRole("img", { name: "Failed" })).toBeTruthy()
  expect(reads()[1]?.body).toEqual({ input: { limit: 50, before: "a2" } })
  expect(screen.queryByRole("button", { name: "Load older entries" })).toBeNull()
  expect(within(screen.getByRole("list", { name: OCT_19 })).getAllByRole("listitem")).toHaveLength(2)
})

test("keeps loaded entries when an older page fails", async () => {
  stubFetch({
    [AUDIT]: (call) =>
      (call.body as { input: { before?: string } }).input.before === undefined
        ? pages(call)
        : { status: 500, body: { type: "about:blank", title: "Internal", status: 500, detail: "older page failed", code: "internal" } },
  })
  renderWithProviders(<AuditPage />)
  await screen.findByText("Create an API token")
  await userEvent.setup().click(screen.getByRole("button", { name: "Load older entries" }))
  expect((await screen.findByText("older page failed")).textContent).toBe("older page failed")
  expect(screen.getByText("Create an API token").textContent).toBe("Create an API token")
  expect(screen.getByRole("button", { name: "Load older entries" }).textContent).toBe("Load older entries")
})

test("says so when there are no entries", async () => {
  stubFetch({ [AUDIT]: { body: { output: { entries: [], nextBefore: null } } } })
  renderWithProviders(<AuditPage />)
  expect((await screen.findByText("No audit entries yet")).textContent).toBe("No audit entries yet")
})

test("shows the server's reason when the read fails", async () => {
  stubFetch({
    [AUDIT]: { status: 403, body: { type: "about:blank", title: "Forbidden", status: 403, detail: "this request needs the read scope", code: "auth.forbidden" } },
  })
  renderWithProviders(<AuditPage />)
  expect((await screen.findByText("this request needs the read scope")).textContent).toBe("this request needs the read scope")
})

test("a member without a host reads how to get one, and the log is not asked for", async () => {
  const calls = stubFetch({ "POST /api/v1/actions/core.host.list/v1/read": noHostYet, [AUDIT]: noHostYet })
  renderWithProviders(<AuditPage />, { session: memberSession() })
  await screen.findByText("An admin can give you access to hosts.")
  expect(screen.queryByRole("alert")).toBeNull()
  expect(calls.some((c) => c.path.includes("core.audit.list"))).toBe(false)
})

test("names who did what to which object, with the ids in the titles", async () => {
  stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [makeHost({ id: "h1", name: "web-1" })] } } },
    "POST /api/v1/actions/core.user.directory/v1/read": { body: { output: { users: [{ id: "u1", username: "ann" }] } } },
    "POST /api/v1/actions/core.token.list/v1/read": { body: { output: { tokens: [{ id: "t1", name: "laptop" }] } } },
    [AUDIT]: {
      body: {
        output: {
          entries: [
            entry("a4", "docker.container.stop", { hostId: "h1", input: { container: "shop-db", timeoutSeconds: 10 } }),
            entry("a3", "core.group.create", { actor: "token:t1", input: { name: "Databases" } }),
            entry("a2", "core.update.apply", { actor: "local:root@h1", hostId: "gone" }),
            entry("a1", "core.auth.login", { actor: "user:u9", input: null }),
          ],
          nextBefore: null,
        },
      },
    },
  })
  renderWithProviders(<AuditPage />)
  expect((await screen.findByLabelText("User: ann")).getAttribute("title")).toBe("user:u1")
  screen.getByLabelText("Object: shop-db")
  expect(screen.getByLabelText("Host: web-1").getAttribute("title")).toBe("h1")
  screen.getByLabelText("Object: Databases")
  screen.getByLabelText("User: API token laptop")
  screen.getByLabelText("User: root on web-1")
  screen.getByLabelText("Host: gone")
  screen.getByLabelText("User: a deleted user")
  expect(screen.getAllByLabelText(/^Object: /)).toHaveLength(2)
})

test("a revoked token keeps its name, though its id was typed", async () => {
  const id = "01KBXYZ7ABCDEFGH1234567890"
  stubFetch({
    "POST /api/v1/actions/core.token.list/v1/read": { body: { output: { tokens: [{ id, name: "laptop" }] } } },
    [AUDIT]: { body: { output: { entries: [entry("a1", "core.token.revoke", { input: { id }, object: id })], nextBefore: null } } },
  })
  renderWithProviders(<AuditPage />)
  expect((await screen.findByLabelText("Object: laptop")).getAttribute("title")).toBe(id)
})

test("a deleted user is said to be one, and the log can be narrowed to its entries", async () => {
  const calls = stubFetch({
    "POST /api/v1/actions/core.user.directory/v1/read": { body: { output: { users: [{ id: "u1", username: "ann" }] } } },
    [AUDIT]: { body: { output: { entries: [entry("a1", "core.auth.login", { actor: "user:01GONE" })], nextBefore: null } } },
  })
  renderWithProviders(<AuditPage />)
  expect((await screen.findByLabelText("User: a deleted user")).getAttribute("title")).toBe("user:01GONE")
  await choose(userEvent.setup(), "User", "Deleted user …GONE")
  await waitFor(() => expect(calls[calls.length - 1]?.body).toEqual({ input: { limit: 50, actor: "user:01GONE" } }))
})

test("a member reads the names of its own tokens, and no name of others", async () => {
  const calls = stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [makeHost({ id: "h1", name: "web-1", scope: "read" })] } } },
    "POST /api/v1/actions/core.token.list/v1/read": { body: { output: { tokens: [{ id: "t1", name: "laptop" }] } } },
    [AUDIT]: { body: { output: { entries: ["user:u-member", "user:u1", "token:t1", "token:t2"].map((actor, i) => entry(`a${i}`, "docker.container.stop", { hostId: "h1", actor })), nextBefore: null } } },
  })
  renderWithProviders(<AuditPage />, { session: memberSession() })
  await screen.findByLabelText("User: API token laptop")
  screen.getByLabelText("User: mia")
  expect(screen.getByLabelText("User: another user").getAttribute("title")).toBe("user:u1")
  expect(screen.getByLabelText("User: an API token").getAttribute("title")).toBe("token:t2")
  expect(calls.some((c) => /core\.(user|group)\./.test(c.path))).toBe(false)
})

test("names the hosts and the id that only the input holds", async () => {
  stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": {
      body: { output: { hosts: ["h1", "h2", "h3", "h4", "h5"].map((id) => makeHost({ id, name: `web-${id.slice(1)}` })) } },
    },
    [AUDIT]: {
      body: {
        output: {
          entries: [
            entry("a6", "core.host.revoke", { input: { hostId: "h1" } }),
            entry("a5", "core.group.set-members", { input: { id: "g1", hostIds: ["h1", "h2"] } }),
            entry("a4", "core.update.rollout", { input: { hosts: ["h1", "h2", "h3", "h4", "h5"], version: "1.2.0" } }),
            entry("a3", "jobs.job.delete", { hostId: "h2", input: { slug: "cleanup" } }),
            entry("a2", "databases.volume.delete", { hostId: "h2", input: { volume: "darkpanel-db-shop" } }),
            entry("a1", "npm.certificate.remove", { hostId: "h2", input: { id: 7 } }),
          ],
          nextBefore: null,
        },
      },
    },
  })
  renderWithProviders(<AuditPage />)
  await screen.findByLabelText("Host: web-1")
  screen.getByLabelText("Object: g1")
  screen.getByLabelText("Host: web-1, web-2")
  screen.getByLabelText("Host: web-1, web-2, web-3 and 2 more")
  screen.getByLabelText("Object: cleanup")
  screen.getByLabelText("Object: darkpanel-db-shop")
  screen.getByLabelText("Object: 7")
  expect(screen.getAllByLabelText("Host: web-2")).toHaveLength(3)
})

test("names a group, a token and a file, and keeps the id of one that is gone", async () => {
  stubFetch({
    "POST /api/v1/actions/core.group.list/v1/read": {
      body: { output: { groups: [{ id: "g1", name: "Databases", createdAt: "2026-10-19T08:00:00Z", hostIds: [], hostCount: 0, grantCount: 0 }] } },
    },
    "POST /api/v1/actions/core.token.list/v1/read": { body: { output: { tokens: [{ id: "t1", name: "laptop" }] } } },
    [AUDIT]: {
      body: {
        output: {
          entries: [
            entry("a5", "core.group.set-members", { input: { id: "g1", hostIds: [] } }),
            entry("a4", "core.group.delete", { input: { id: "g2" } }),
            entry("a3", "core.token.revoke", { input: { id: "t1" } }),
            entry("a2", "console.file.delete", { hostId: "h1", input: { path: "/srv/www/old.html" } }),
            entry("a1", "npm.proxyhost.update", { hostId: "h1", input: { id: 7, domains: ["shop.example.com"] } }),
          ],
          nextBefore: null,
        },
      },
    },
  })
  renderWithProviders(<AuditPage />)
  await screen.findByLabelText("Object: Databases")
  screen.getByLabelText("Object: g2")
  await screen.findByLabelText("Object: laptop")
  screen.getByLabelText("Object: /srv/www/old.html")
  screen.getByLabelText("Object: shop.example.com")
})

test("does not link a change made on the controller socket, which the API does not show", async () => {
  stubFetch({
    [AUDIT]: {
      body: {
        output: {
          entries: [
            entry("a3", "core.user.activate", { actor: "local:root@h1", changeId: "c3", result: "error", errorCode: "request.invalid_input" }),
            entry("a2", "firewall.rule.add", { actor: "local:root@h1", hostId: "h1", changeId: "c2" }),
          ],
          nextBefore: null,
        },
      },
    },
  })
  renderWithProviders(<AuditPage />)
  await screen.findByText("Activate a user")
  expect(screen.getAllByRole("link").map((a) => a.getAttribute("href"))).toEqual(["/changes/c2"])
})

test("never renders the rest of an entry's input, so a token in it stays hidden", async () => {
  const secret = "dpt_0123456789abcdef0123456789abcdef"
  stubFetch({
    [AUDIT]: { body: { output: { entries: [entry("a3", "demo.set", { hostId: "h1", input: { token: secret } })], nextBefore: null } } },
  })
  const { container } = renderWithProviders(<AuditPage />)
  await screen.findAllByText("demo.set")
  expect(container.textContent).not.toContain("dpt_")
  expect(container.innerHTML).not.toContain(secret)
})

const GONE = "01MAV42M6S6PQFAYGE0CDD61FR"
const KEPT = "01MAV40WP2HNHMZESJ7MN6XY6P"

test("names what is gone as its deletion did, what is there as its list does, and leaves the ids behind the names", async () => {
  const calls = stubFetch({
    "POST /api/v1/actions/backups.destination.list/v1/read": { body: { output: { destinations: [{ id: KEPT, name: "offsite" }] } } },
    [AUDIT]: {
      body: {
        output: {
          entries: [
            entry("a5", "backups.destination.delete", { changeId: "c5", input: { id: GONE }, object: "nas" }),
            entry("a4", "backups.repo.forget", { hostId: "h1", input: { destination: GONE } }),
            entry("a3", "backups.repo.forget", { hostId: "h1", input: { destination: KEPT } }),
            entry("a2", "core.host.delete", { input: { hostId: "01MATVME5036ETDM7PVXNANCMB" }, object: "old-web" }),
            entry("a1", "backups.plan.create", { hostId: "h1", input: { repo: KEPT, slug: "nightly" } }),
          ],
          nextBefore: null,
        },
      },
    },
  })
  renderWithProviders(<AuditPage />)
  expect((await screen.findByLabelText("Object: offsite")).getAttribute("title")).toBe(KEPT)
  expect(screen.getAllByLabelText("Object: nas").map((f) => f.getAttribute("title"))).toEqual([GONE, GONE])
  screen.getByLabelText("Host: old-web")
  screen.getByLabelText("Object: nightly")
  await screen.findByRole("link", { name: "Delete a backup destination" })
  expect(calls.filter((c) => /\.list\/v1\/read$/.test(c.path) && /notify|monitors|metrics/.test(c.path))).toHaveLength(0)
})

test("a container has its name with its short id behind it, in an entry without the name too, and the one it had at the time", async () => {
  const web = "0e1c0aa145b8".padEnd(64, "a")
  const gone = "702510d07997".padEnd(64, "b")
  const renamed = "3f9b2c71d0aa".padEnd(64, "c")
  stubFetch({
    [AUDIT]: {
      body: {
        output: {
          entries: [
            entry("a3", "docker.container.start", { hostId: "h1", input: { container: web }, object: "blog-web-1" }),
            entry("a2", "docker.container.stop", { hostId: "h1", input: { container: web } }),
            entry("a1", "docker.container.stop", { hostId: "h1", input: { container: gone } }),
            entry("a0", "docker.container.stop", { hostId: "h1", input: { container: renamed } }),
            entry("b9", "docker.container.start", { hostId: "h1", input: { container: renamed }, object: "blog-new" }),
            entry("b8", "docker.container.stop", { hostId: "h1", input: { container: renamed }, object: "blog-old" }),
          ],
          nextBefore: null,
        },
      },
    },
  })
  renderWithProviders(<AuditPage />)
  const named = await screen.findAllByLabelText("Object: blog-web-1 (0e1c0aa145b8)")
  expect(named.map((e) => e.title)).toEqual([web, web])
  expect(screen.getByLabelText("Object: 702510d07997").title).toBe(gone)
  expect(screen.getAllByLabelText("Object: blog-new (3f9b2c71d0aa)")).toHaveLength(2)
  expect(screen.getAllByLabelText("Object: blog-old (3f9b2c71d0aa)")).toHaveLength(1)
})

test("the entries stand under their days", async () => {
  stubFetch({
    [AUDIT]: {
      body: { output: { entries: [entry("a3", "core.auth.login", { at: "2026-10-20T12:00:00Z" }), entry("a2", "core.auth.logout", { at: "2026-10-19T12:10:00Z" }), entry("a1", "core.auth.login", { at: "2026-10-19T12:00:00Z" })], nextBefore: null } },
    },
  })
  renderWithProviders(<AuditPage />)
  await screen.findByRole("heading", { level: 2, name: OCT_20 })
  expect(within(screen.getByRole("list", { name: OCT_20 })).getAllByRole("listitem")).toHaveLength(1)
  expect(within(screen.getByRole("list", { name: OCT_19 })).getAllByRole("listitem")).toHaveLength(2)
})

test("the log is narrowed to a host, a user and an action, which the address keeps", async () => {
  const calls = stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [makeHost({ id: "h1", name: "web-1" })] } } },
    "POST /api/v1/actions/core.user.directory/v1/read": { body: { output: { users: [{ id: "u1", username: "ann" }] } } },
    [AUDIT]: (call) => ({ body: { output: { entries: (call.body as { input: { action?: string } }).input.action === undefined ? [entry("a1", "jobs.job.run", { hostId: "h1" })] : [], nextBefore: null } } }),
  })
  const user = userEvent.setup()
  renderWithProviders(<AuditPage />, { path: "/?host=h1" })
  // Named once the hosts and the users are known, which the filters offer too.
  await screen.findByLabelText("User: ann")
  await choose(user, "User", "ann")
  const action = screen.getByRole("combobox", { name: "Action" })
  await user.click(action)
  await user.type(action, "delete job")
  await user.click(await screen.findByRole("option", { name: "Delete a job" }))
  await screen.findByText("No entry matches")
  const reads = calls.filter((c) => c.path.includes("core.audit.list")).map((c) => (c.body as { input: object }).input)
  expect(reads[0]).toEqual({ limit: 50, hostId: "h1" })
  expect(reads[reads.length - 1]).toEqual({ limit: 50, hostId: "h1", actor: "user:u1", action: "jobs.job.delete" })
  expect((action as HTMLInputElement).value).toBe("Delete a job")
  expect(screen.getByTestId("location").textContent).toContain("host=h1&user=user%3Au1&action=jobs.job.delete")
  await user.click(screen.getByRole("button", { name: "Clear the filters" }))
  await screen.findByText("Run a job")
  expect(screen.getByTestId("location").textContent).toBe("/")
})
