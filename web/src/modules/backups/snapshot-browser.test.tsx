import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { afterEach, describe, expect, test, vi } from "vitest"
import { snapshotLs, snapshotsDefault } from "@/modules/m12-fixtures"
import { renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import BackupsRoutes from "./routes"

const LS = "POST /api/v1/hosts/h1/actions/backups.snapshot.ls/v1/read"
const ok = (output: unknown): StubResponse => ({ body: { output } })
const ID = snapshotsDefault[0]!.id

type Input = { repo: string; snapshot: string; path: string; cursor?: string }

function render(ls: (input: Input) => StubResponse | Promise<StubResponse>, path = `/hosts/h1/backups/snapshots/dst-01/${ID}`) {
  const asked: Input[] = []
  const handler: StubHandler = (c) => {
    const { input } = c.body as { input: Input }
    asked.push(input)
    return ls(input)
  }
  stubFetch({ [LS]: handler })
  renderWithProviders(
    <Routes>
      <Route path="/hosts/:hostId/backups/*" element={<BackupsRoutes hostId="h1" />} />
    </Routes>,
    { path, hostScope: "read" },
  )
  return asked
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe("snapshot browser", () => {
  test("opens the root, walks into folders and back by the path", async () => {
    const asked = render(({ path }) =>
      ok(path === "/" ? { path, entries: [{ name: "srv", type: "dir", size: 0, mtime: "2026-12-01T00:00:00Z" }] } : { ...snapshotLs, path }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole("link", { name: "srv/" }))
    const table = await screen.findByRole("table", { name: "Folder entries" })
    await within(table).findByText("docker-compose.yml")
    await waitFor(() => expect(document.activeElement?.textContent).toBe("srv"))
    await user.click(within(table).getByRole("link", { name: "config/" }))
    const trail = screen.getByRole("navigation", { name: "Path" })
    await waitFor(() => expect(within(trail).getByText("config").getAttribute("aria-current")).toBe("page"))
    await user.click(within(trail).getByRole("link", { name: "/ (the snapshot's root)" }))
    await waitFor(() => expect(within(trail).queryByText("srv")).toBeNull())
    expect(asked.slice(0, 3)).toEqual(["/", "/srv", "/srv/config"].map((path) => ({ repo: "dst-01", snapshot: ID, path })))
  })

  test("says what each entry is, and the size of files only", async () => {
    render(() => ok({ path: "/", entries: [...snapshotLs.entries, { name: "tty", type: "chardev", size: 0, mtime: "2026-12-01T00:00:00Z" }] }))
    const table = await screen.findByRole("table", { name: "Folder entries" })
    const cells = (name: string) => within(within(table).getByText(name).closest("tr")!).getAllByRole("cell").map((c) => c.textContent)
    expect(cells("docker-compose.yml").slice(1, 3)).toEqual(["File", "2.4 KiB"])
    expect(cells("current").slice(1, 3)).toEqual(["Link", "—"])
    expect(cells("tty").slice(1, 3)).toEqual(["Other", "—"])
    expect(within(table).queryByRole("link", { name: "current" })).toBeNull()
  })

  test("a folder whose name needs escaping is asked for as it is", async () => {
    const asked = render(({ path }) => ok({ path, entries: path === "/" ? [{ name: "a&b #1%", type: "dir", size: 0, mtime: "2026-12-01T00:00:00Z" }] : [] }))
    await userEvent.setup().click(await screen.findByRole("link", { name: "a&b #1%/" }))
    expect(await screen.findByText("This folder is empty.")).toBeTruthy()
    expect(asked[asked.length - 1]?.path).toBe("/a&b #1%")
  })

  test("a folder of more than one page has Show more", async () => {
    const asked = render(({ cursor }) => ok(cursor === undefined ? { ...snapshotLs, cursor: "next" } : { path: "/", entries: [{ name: "last.txt", type: "file", size: 1, mtime: "2026-12-01T00:00:00Z" }] }))
    await userEvent.setup().click(await screen.findByRole("button", { name: "Show more" }))
    expect(await screen.findByText("last.txt")).toBeTruthy()
    expect(asked[asked.length - 1]?.cursor).toBe("next")
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull()
  })

  test("a folder loads in its place", async () => {
    render(() => new Promise<StubResponse>(() => {}))
    expect((await screen.findByRole("status", { name: "Loading the folder" })).children.length).toBeGreaterThan(0)
    expect(screen.getByRole("navigation", { name: "Path" })).toBeTruthy()
  })

  test("a folder that cannot be read says why and can be retried", async () => {
    let broken = true
    render(() => (broken ? { status: 503, body: { type: "about:blank", title: "x", status: 503, detail: "the destination did not answer", code: "unavailable" } } : ok(snapshotLs)))
    expect(await screen.findByText("Couldn't load the folder: the destination did not answer")).toBeTruthy()
    broken = false
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }))
    expect(await screen.findByText("docker-compose.yml")).toBeTruthy()
  })
})
