import { fireEvent, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Link, Route, Routes } from "react-router"
import { afterEach, expect, test, vi } from "vitest"
import type { Host } from "@/api/types"
import { renderWithProviders, stubFetch } from "@/test/utils"
import { ConsolePage } from "./console-page"
import type { TerminalSurface } from "./terminal"

const surface: TerminalSurface = {
  cols: 80,
  rows: 24,
  write: () => {},
  onData: () => () => {},
  onResize: () => () => {},
  fit: () => {},
  focus: () => {},
  dispose: () => {},
}

const host: Host = {
  id: "h1", name: "web-1", scope: "admin", isLocal: false, state: "enrolled", online: true, lastSeenAt: null, agentVersion: "1.0.0",
  protocolVersion: 1, os: "debian-12", arch: "amd64", supported: true, ingestion: null,
  modules: [{ id: "console", version: 1, enabled: true, available: true, reason: null, checkedAt: null }],
}

afterEach(() => {
  vi.unstubAllGlobals()
})

// Mounting the terminal asks its code and opens a root shell, so a link that
// opens the files must not mount it before its tab is shown.
test("a ?path= link opens the files without asking the terminal's code; the Terminal tab then asks it", async () => {
  const calls = stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [host] } } },
    "GET /api/v1/hosts/h1/files/list": { body: { path: "/srv", entries: [] } },
    "POST /api/v1/hosts/h1/channels/console/terminal/ticket": { body: { ticket: "T1" } },
  })
  renderWithProviders(<ConsolePage hostId="h1" openSurface={() => surface} />, { path: "/?path=/srv" })
  await waitFor(() => expect(calls.some((c) => c.path.includes("/files/list"))).toBe(true))
  await new Promise((r) => setTimeout(r, 100))
  expect(screen.queryByLabelText("Authenticator code")).toBeNull()
  expect(calls.some((c) => c.path.endsWith("/terminal/ticket"))).toBe(false)
  await userEvent.setup().click(screen.getByRole("tab", { name: "Terminal" }))
  expect(await screen.findByLabelText("Authenticator code")).toBeTruthy()
})

test("text that is not saved outlives the Terminal tab, and a link asks before it is lost", async () => {
  stubFetch({
    "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [host] } } },
    "GET /api/v1/hosts/h1/files/list": {
      body: { path: "/srv", entries: [{ name: "a.txt", type: "file", size: 2, mode: "0644", uid: 0, gid: 0, owner: "root", group: "root", modified: "2026-12-27T08:00:00Z" }] },
    },
    "GET /api/v1/hosts/h1/files/read": { body: "a\n", headers: { "Content-Type": "text/plain; charset=utf-8", "Darkpanel-Sha256": "s" } },
    "POST /api/v1/hosts/h1/channels/console/terminal/ticket": { body: { ticket: "T1" } },
  })
  renderWithProviders(
    <>
      <Link to="/audit">Audit log</Link>
      <Routes>
        <Route path="/" element={<ConsolePage hostId="h1" openSurface={() => surface} />} />
        <Route path="/audit" element={<p>Audit content</p>} />
      </Routes>
    </>,
    { path: "/?path=/srv" },
  )
  const user = userEvent.setup()
  await user.click(await screen.findByRole("button", { name: "Actions for a.txt" }))
  await user.click(await screen.findByRole("menuitem", { name: /^Edit/ }))
  await user.type(await screen.findByLabelText("/srv/a.txt"), "typed")
  const files = screen.getByRole("tab", { name: "Files" })
  fireEvent.click(screen.getByRole("tab", { name: "Terminal" }))
  await waitFor(() => expect(files.getAttribute("aria-selected")).toBe("false"))
  fireEvent.click(files)
  await waitFor(() => expect(files.getAttribute("aria-selected")).toBe("true"))
  expect(screen.getByLabelText<HTMLTextAreaElement>("/srv/a.txt").value).toContain("typed")

  const audit = screen.getByRole("link", { name: "Audit log", hidden: true })
  fireEvent.click(audit)
  await screen.findByText("Discard your changes to /srv/a.txt?")
  fireEvent.click(screen.getByText("Keep editing"))
  await waitFor(() => expect(screen.queryByText("Discard your changes to /srv/a.txt?")).toBeNull())
  expect(screen.queryByText("Audit content")).toBeNull()
  fireEvent.click(audit)
  fireEvent.click(await screen.findByText("Discard changes"))
  await screen.findByText("Audit content")
})
