import { screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import type { AuditEntry } from "@/api/types"
import { makeHost, memberSession, noHostYet, renderWithProviders, stubFetch, type FetchCall } from "@/test/utils"
import { AuditPage } from "./audit"

const AUDIT = "POST /api/v1/actions/core.audit.list/v1/read"

function entry(id: string, action: string, extra: Partial<AuditEntry> = {}): AuditEntry {
  return {
    id, at: "2026-10-19T08:00:00Z", actor: "user:u1", hostId: null, action, version: 1, phase: "apply",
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
  expect((await screen.findByText("core.token.create/v1")).textContent).toBe("core.token.create/v1")
  expect(screen.getByText("h1").textContent).toBe("h1")
  expect(screen.getByRole("link", { name: "core.token.create/v1" }).getAttribute("href")).toBe("/changes/c2")
  const reads = () => calls.filter((c) => c.path.includes("core.audit.list"))
  expect(reads()[0]?.body).toEqual({ input: { limit: 50 } })

  await userEvent.setup().click(screen.getByRole("button", { name: "Load older entries" }))
  expect((await screen.findByText("core.auth.login/v1")).textContent).toBe("core.auth.login/v1")
  expect(screen.getByText("auth.invalid_credentials").textContent).toBe("auth.invalid_credentials")
  expect(screen.getByRole("img", { name: "Failed" })).toBeTruthy()
  expect(reads()[1]?.body).toEqual({ input: { limit: 50, before: "a2" } })
  expect(screen.queryByRole("button", { name: "Load older entries" })).toBeNull()
  expect(within(screen.getByRole("list", { name: "Timeline" })).getAllByRole("listitem")).toHaveLength(2)
})

test("keeps loaded entries when an older page fails", async () => {
  stubFetch({
    [AUDIT]: (call) =>
      (call.body as { input: { before?: string } }).input.before === undefined
        ? pages(call)
        : { status: 500, body: { type: "about:blank", title: "Internal", status: 500, detail: "older page failed", code: "internal" } },
  })
  renderWithProviders(<AuditPage />)
  await screen.findByText("core.token.create/v1")
  await userEvent.setup().click(screen.getByRole("button", { name: "Load older entries" }))
  expect((await screen.findByText("older page failed")).textContent).toBe("older page failed")
  expect(screen.getByText("core.token.create/v1").textContent).toBe("core.token.create/v1")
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
  expect((await screen.findByLabelText("Actor: ann")).getAttribute("title")).toBe("user:u1")
  screen.getByLabelText("Object: shop-db")
  expect(screen.getByLabelText("Host: web-1").getAttribute("title")).toBe("h1")
  screen.getByLabelText("Object: Databases")
  screen.getByLabelText("Actor: API token laptop")
  screen.getByLabelText("Actor: root on web-1")
  screen.getByLabelText("Host: gone")
  screen.getByLabelText("Actor: user:u9")
  expect(screen.getAllByLabelText(/^Object: /)).toHaveLength(2)
})

test("a member reads the names of its own tokens, and no name of others", async () => {
  const calls = stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [makeHost({ id: "h1", name: "web-1", scope: "read" })] } } },
    "POST /api/v1/actions/core.token.list/v1/read": { body: { output: { tokens: [{ id: "t1", name: "laptop" }] } } },
    [AUDIT]: { body: { output: { entries: ["user:u-member", "user:u1", "token:t1", "token:t2"].map((actor, i) => entry(`a${i}`, "docker.container.stop", { hostId: "h1", actor })), nextBefore: null } } },
  })
  renderWithProviders(<AuditPage />, { session: memberSession() })
  await screen.findByLabelText("Actor: API token laptop")
  screen.getByLabelText("Actor: mia")
  expect(screen.getByLabelText("Actor: another user").getAttribute("title")).toBe("user:u1")
  expect(screen.getByLabelText("Actor: an API token").getAttribute("title")).toBe("token:t2")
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
  await screen.findByText("core.user.activate/v1")
  expect(screen.getAllByRole("link").map((a) => a.getAttribute("href"))).toEqual(["/changes/c2"])
})

test("never renders the rest of an entry's input, so a token in it stays hidden", async () => {
  const secret = "dpt_0123456789abcdef0123456789abcdef"
  stubFetch({
    [AUDIT]: { body: { output: { entries: [entry("a3", "demo.set", { hostId: "h1", input: { token: secret } })], nextBefore: null } } },
  })
  const { container } = renderWithProviders(<AuditPage />)
  await screen.findByText("demo.set/v1")
  expect(container.textContent).not.toContain("dpt_")
  expect(container.innerHTML).not.toContain(secret)
})
