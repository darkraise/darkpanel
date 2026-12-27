import { act, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { expect, test } from "vitest"
import { request } from "@/api/client"
import type { Session } from "@/api/types"
import { renderWithProviders, stubFetch, type StubResponse } from "@/test/utils"
import { LoginPage } from "@/pages/login"
import { RequireSession, SessionProvider } from "./session"
import { useSession } from "./use-session"

function sessionWith(csrfToken: string): Session {
  return {
    user: { id: "u1", username: "admin", role: "admin", allHosts: "admin", state: "active", createdAt: "2026-10-19T08:00:00Z" },
    csrfToken,
    expiresAt: "2026-10-19T20:00:00Z",
    token: null,
  }
}

function Sender() {
  const { status } = useSession()
  if (status === "loading") return null
  return <button onClick={() => void request("POST", "/api/v1/ping").catch(() => undefined)}>Send</button>
}

test("a rejected CSRF token is replaced by one re-probe of the session", async () => {
  let probes = 0
  const calls = stubFetch({
    "GET /api/v1/auth/session": () => ({ body: sessionWith(++probes === 1 ? "csrf-old" : "csrf-new") }),
    "POST /api/v1/ping": (call) =>
      call.headers.get("X-CSRF-Token") === "csrf-new"
        ? { status: 204 }
        : { status: 403, body: { type: "about:blank", title: "CSRF", status: 403, detail: "bad csrf token", code: "auth.csrf" } },
  })
  renderWithProviders(
    <SessionProvider>
      <Sender />
    </SessionProvider>,
  )
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Send" }))
  await waitFor(() => expect(probes).toBe(2))

  await user.click(screen.getByRole("button", { name: "Send" }))
  await waitFor(() => expect(calls.filter((c) => c.method === "POST")).toHaveLength(2))
  const pings = calls.filter((c) => c.method === "POST")
  expect(pings.map((c) => c.headers.get("X-CSRF-Token"))).toEqual(["csrf-old", "csrf-new"])
  expect(probes).toBe(2)
})

test("a failing re-probe ends the session", async () => {
  let probes = 0
  stubFetch({
    "GET /api/v1/auth/session": () =>
      ++probes === 1
        ? { body: sessionWith("csrf-old") }
        : { status: 401, body: { type: "about:blank", title: "Auth", status: 401, detail: "log in", code: "auth.required" } },
    "POST /api/v1/ping": { status: 403, body: { type: "about:blank", title: "CSRF", status: 403, detail: "bad csrf token", code: "auth.csrf" } },
  })
  function Probe() {
    const { session } = useSession()
    return <p>{session === null ? "signed out" : "signed in"}</p>
  }
  renderWithProviders(
    <SessionProvider>
      <Sender />
      <Probe />
    </SessionProvider>,
  )
  await userEvent.setup().click(await screen.findByRole("button", { name: "Send" }))
  await screen.findByText("signed out")
  expect(probes).toBe(2)
})

test("a session that ended under an open page is told on the sign-in page, and a logout is not", async () => {
  let live = true
  const refused = { status: 401, body: { type: "about:blank", title: "Auth", status: 401, detail: "log in", code: "auth.required" } }
  stubFetch({
    "GET /api/v1/auth/session": () => (live ? { body: sessionWith("csrf-1") } : refused),
    "POST /api/v1/actions/core.host.list/v1/read": () => (live ? { body: { output: { hosts: [] } } } : refused),
    "POST /api/v1/ping": () => (live ? { status: 204 } : refused),
    "POST /api/v1/auth/logout": { status: 204 },
  })
  const told = /^Your session ended\./
  function LogOut() {
    const { logout } = useSession()
    return <button onClick={() => void logout()}>Log out here</button>
  }
  const show = () =>
    renderWithProviders(
      <SessionProvider>
        <Sender />
        <LogOut />
        <Routes>
          <Route path="/login" element={<LoginPage />} />
          <Route path="*" element={<RequireSession>Signed in</RequireSession>} />
        </Routes>
      </SessionProvider>,
      { path: "/alerts" },
    )
  const user = userEvent.setup()
  const first = show()
  await screen.findByText("Signed in")
  live = false
  await user.click(screen.getByRole("button", { name: "Send" }))
  expect(await screen.findByText(told)).toBeTruthy()
  first.unmount()

  live = true
  show()
  await screen.findByText("Signed in")
  await user.click(screen.getByRole("button", { name: "Log out here" }))
  await screen.findByRole("heading", { name: "Sign in to Darkpanel" })
  expect(screen.queryByText(told)).toBeNull()
})

function Switcher() {
  const { session, setSession } = useSession()
  return (
    <>
      <p data-testid="csrf">{session?.csrfToken ?? "signed out"}</p>
      <button onClick={() => setSession(sessionWith("csrf-a"))}>Log in as A</button>
      <button onClick={() => setSession(null)}>Log out</button>
      <button onClick={() => setSession(sessionWith("csrf-b"))}>Log in as B</button>
    </>
  )
}

test.each<[string, () => StubResponse]>([
  ["answers with the old session", () => ({ body: sessionWith("csrf-stale") })],
  ["answers auth.required", () => ({ status: 401, body: { type: "about:blank", title: "Auth", status: 401, detail: "log in", code: "auth.required" } })],
  ["cannot reach the controller", () => {
    throw new TypeError("Failed to fetch")
  }],
])("a session probe that %s after a logout and a new login leaves the new session", async (_, answer) => {
  let release: () => void = () => {}
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  stubFetch({
    "GET /api/v1/auth/session": async () => {
      await gate
      return answer()
    },
  })
  renderWithProviders(
    <SessionProvider>
      <Switcher />
    </SessionProvider>,
  )
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Log in as A" }))
  await user.click(screen.getByRole("button", { name: "Log out" }))
  await user.click(screen.getByRole("button", { name: "Log in as B" }))
  expect(screen.getByTestId("csrf").textContent).toBe("csrf-b")

  await act(async () => {
    release()
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
  expect(screen.getByTestId("csrf").textContent).toBe("csrf-b")
})

test("a CSRF rejection after a new login re-probes while a probe from before is still running", async () => {
  let release: () => void = () => {}
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  let probes = 0
  stubFetch({
    "GET /api/v1/auth/session": async () => {
      if (++probes === 1) {
        await gate
        return { body: sessionWith("csrf-stale") }
      }
      return { body: sessionWith("csrf-new") }
    },
    "POST /api/v1/ping": { status: 403, body: { type: "about:blank", title: "CSRF", status: 403, detail: "bad csrf token", code: "auth.csrf" } },
  })
  renderWithProviders(
    <SessionProvider>
      <Switcher />
      <Sender />
    </SessionProvider>,
  )
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Log in as A" }))
  await user.click(screen.getByRole("button", { name: "Log out" }))
  await user.click(screen.getByRole("button", { name: "Log in as B" }))
  await user.click(screen.getByRole("button", { name: "Send" }))
  await waitFor(() => expect(screen.getByTestId("csrf").textContent).toBe("csrf-new"))
  expect(probes).toBe(2)

  await act(async () => {
    release()
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
  expect(screen.getByTestId("csrf").textContent).toBe("csrf-new")
})
