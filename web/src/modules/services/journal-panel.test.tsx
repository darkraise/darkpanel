import { act, fireEvent, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest"
import { journalEntries } from "@/modules/m11-fixtures"
import { EvtSource } from "@/test/evt-source"
import { renderWithProviders, stubFetch } from "@/test/utils"
import { MAX_LINES, reconnectDelay, resume, type JournalEntry, type JournalLine } from "./journal"
import { JournalPanel } from "./journal-panel"

function streams(): EvtSource[] {
  return EvtSource.instances.filter((s) => s.url.includes("/streams/services/journal-follow"))
}

function latest(): EvtSource {
  const all = streams()
  const s = all[all.length - 1]
  if (s === undefined) throw new Error("no journal stream opened")
  return s
}

function render(unit = "nginx.service") {
  stubFetch({})
  return renderWithProviders(<JournalPanel hostId="h1" unit={unit} onUnitChange={() => {}} />)
}

beforeEach(() => {
  EvtSource.instances = []
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe("resume", () => {
  const e = (time: number, message: string): JournalEntry => ({ time, priority: 6, message })
  const lines = (...es: JournalEntry[]): JournalLine[] => es.map((x, id) => ({ ...x, id }))

  test("a stream that starts before the first line held takes the place of all", () => {
    expect(resume(lines(e(7, "b"), e(8, "c")), e(6, "a"))).toEqual({ held: [], gap: false })
  })

  test("one that starts earlier within the first second held does too", () => {
    expect(resume(lines(e(7, "b"), e(7, "c"), e(8, "end")), e(7, "a"))).toEqual({ held: [], gap: false })
  })

  test("among lines of one time it says that some may be missing", () => {
    expect(resume(lines(e(7, "b"), e(7, "c")), e(7, "a"))).toEqual({ held: [], gap: true })
  })
})

describe("follow behaviour", () => {
  test("follows the unit's journal, loading until the stream answers", () => {
    render()
    expect(screen.getByRole("status", { name: "Connecting to the journal" })).toBeTruthy()
    expect(screen.queryByRole("log")).toBeNull()
    const url = new URL(latest().url, "http://localhost")
    expect(url.pathname).toBe("/api/v1/hosts/h1/streams/services/journal-follow")
    expect(url.searchParams.get("unit")).toBe("nginx.service")
    expect(url.searchParams.get("priority")).toBe("6")
  })

  test("scrolling up pauses following and shows Following paused with Jump to latest", async () => {
    render()
    act(() => {
      for (const e of journalEntries(20)) latest().emit("data", e)
    })
    const log = screen.getByRole("log", { name: "Journal entries" })
    expect(screen.getByText("Following")).toBeTruthy()
    expect(screen.getByText("Starts with the last 100 lines; the last 2000 stay in view.")).toBeTruthy()
    Object.defineProperty(log, "scrollHeight", { configurable: true, value: 1000 })
    Object.defineProperty(log, "clientHeight", { configurable: true, value: 200 })
    log.scrollTop = 100
    fireEvent.scroll(log)
    expect(screen.getByText("Following paused")).toBeTruthy()
    expect(screen.queryByText("Following")).toBeNull()
    await userEvent.setup().click(screen.getByRole("button", { name: "Jump to latest" }))
    expect(screen.queryByText("Following paused")).toBeNull()
  })

  test("a dropped stream shows Reconnecting… and reconnects with a growing delay", () => {
    vi.useFakeTimers()
    render()
    act(() => latest().emit("data", journalEntries(1)[0]))
    act(() => latest().fail())
    expect(screen.getByText("Reconnecting…")).toBeTruthy()
    expect(streams()).toHaveLength(1)
    act(() => vi.advanceTimersByTime(reconnectDelay(0)))
    expect(streams()).toHaveLength(2)
    expect(new URL(latest().url, "http://localhost").searchParams.get("since")).not.toBeNull()
    act(() => latest().fail())
    act(() => vi.advanceTimersByTime(reconnectDelay(0)))
    expect(streams()).toHaveLength(2)
    act(() => vi.advanceTimersByTime(reconnectDelay(1) - reconnectDelay(0)))
    expect(streams()).toHaveLength(3)
    expect([reconnectDelay(0), reconnectDelay(1), reconnectDelay(2), reconnectDelay(10)]).toEqual([1000, 2000, 4000, 30_000])
  })

  // A program's lines that arrive together share one time.
  const at = (time: number, ...messages: string[]) => messages.map((message) => ({ time, priority: 6, unit: "nginx.service", message }))
  const send = (entries: unknown[]) =>
    act(() => {
      for (const e of entries) latest().emit("data", e)
      vi.advanceTimersByTime(100)
    })
  const shown = () => screen.getAllByRole("listitem").map((li) => li.lastElementChild?.textContent ?? li.textContent)
  const GAP = "Lines may be missing here: too many came at once."

  test("shows every line of one time, twice the same one too", () => {
    vi.useFakeTimers()
    render()
    send(at(5_000_000, "Traceback", "", "", "FATAL the reason"))
    expect(shown()).toEqual(["Traceback", "", "", "FATAL the reason"])
  })

  test("a reconnect goes on where the lines ended, none twice and none missing", () => {
    vi.useFakeTimers()
    render()
    const old = at(4_000_000, "old")
    const burst = at(5_000_007, "one", "two", "two", "three", "four")
    send([...old, ...burst.slice(0, 4)])
    act(() => latest().fail())
    act(() => vi.advanceTimersByTime(reconnectDelay(0)))
    const url = new URL(latest().url, "http://localhost")
    expect([url.searchParams.get("since"), url.searchParams.get("lines")]).toEqual(["5", "500"])
    send([...burst, ...at(6_000_000, "new")])
    expect(shown()).toEqual(["old", "one", "two", "two", "three", "four", "new"])
  })

  test("a reconnect that starts later says that lines may be missing", () => {
    vi.useFakeTimers()
    render()
    send([...at(4_000_000, "old"), ...at(5_000_000, "last")])
    act(() => latest().fail())
    act(() => vi.advanceTimersByTime(reconnectDelay(0)))
    send(at(9_000_000, "much later"))
    expect(shown()).toEqual(["old", "last", GAP, "much later"])
  })

  test("a flood says so and goes on with a button", () => {
    vi.useFakeTimers()
    render()
    send(at(5_000_000, "one"))
    act(() => latest().emit("end", { reason: "overflow" }))
    expect(screen.getByText("More came at once than this page could take, so the stream was closed.")).toBeTruthy()
    expect(shown()).toEqual(["one"])
    fireEvent.click(screen.getByRole("button", { name: "Reconnect" }))
    expect(streams()).toHaveLength(2)
    send(at(5_000_000, "one", "two"))
    expect(shown()).toEqual(["one", "two"])
    expect(screen.queryByRole("button", { name: "Reconnect" })).toBeNull()
  })

  test.each(["expired", "error"])("a stream that ends with %s goes on by itself", (reason) => {
    vi.useFakeTimers()
    render()
    send(at(5_000_000, "one"))
    act(() => latest().emit("end", { reason }))
    act(() => vi.advanceTimersByTime(reconnectDelay(0)))
    expect(streams()).toHaveLength(2)
  })

  test("a stream that ends with an error before its first line says why", () => {
    render()
    act(() => latest().emit("end", { reason: "error", error: { code: "core.stream_limit", detail: "close one first" } }))
    expect(screen.getByText("close one first")).toBeTruthy()
    expect(streams()).toHaveLength(1)
  })

  test("a quiet stream that lasted goes on by itself after an error", () => {
    vi.useFakeTimers()
    render()
    act(() => vi.advanceTimersByTime(11_000))
    act(() => latest().emit("end", { reason: "error", error: { code: "internal", detail: "Internal error" } }))
    expect(screen.queryByText("Internal error")).toBeNull()
    act(() => vi.advanceTimersByTime(reconnectDelay(0)))
    expect(streams()).toHaveLength(2)
  })

  test("a truncated message ends with … (truncated)", () => {
    render()
    act(() => latest().emit("data", { time: 1, priority: 3, unit: "nginx.service", message: "upstream timed out", truncated: true }))
    expect(screen.getByText("upstream timed out… (truncated)")).toBeTruthy()
  })

  test("at most 2000 lines stay rendered", async () => {
    render()
    act(() => {
      for (const e of journalEntries(MAX_LINES + 50)) latest().emit("data", e)
    })
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(MAX_LINES), { timeout: 10_000 })
  }, 30_000)

  test("turning Follow off reads a page of the journal, oldest first", async () => {
    const calls = stubFetch({
      "POST /api/v1/hosts/h1/actions/services.journal.query/v1/read": {
        body: { output: { entries: [{ time: 2_000_000, priority: 6, unit: "nginx.service", message: "second" }, { time: 1_000_000, priority: 6, unit: "init.scope", message: "first" }], more: true } },
      },
    })
    renderWithProviders(<JournalPanel hostId="h1" unit="nginx.service" onUnitChange={() => {}} />)
    await userEvent.setup().click(screen.getByRole("switch", { name: "Follow" }))
    await screen.findByText("first")
    expect(screen.getAllByRole("listitem").map((li) => li.textContent.includes("first"))).toEqual([true, false])
    expect([screen.queryByText("systemd"), screen.queryByText("init.scope")].map((el) => el !== null)).toEqual([true, false])
    expect(screen.getByText(/Only the last 2 lines are shown/)).toBeTruthy()
    const body = calls.find((c) => c.path.includes("journal.query"))?.body as { input: Record<string, unknown> }
    expect(body.input).toMatchObject({ unit: "nginx.service", priority: 6 })
    expect(typeof body.input.since).toBe("number")
  })
})
