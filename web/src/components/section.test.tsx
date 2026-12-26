import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { useInfiniteQuery, useQuery } from "@tanstack/react-query"
import { useState } from "react"
import { describe, expect, test } from "vitest"
import { ApiError } from "@/api/client"
import { focusedName } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import { MorePages, ReadState, ShowMore } from "./section"

const busy = new ApiError(503, "unavailable", "the host is busy")
const FAILED = "Couldn't load the plans: the host is busy"

// held answers each read only when the test says how it ends.
function held<T>() {
  const waiting: { resolve: (value: T) => void; reject: (error: Error) => void }[] = []
  return {
    waiting,
    read: () => new Promise<T>((resolve, reject) => waiting.push({ resolve, reject })),
    // The query tells the page some ticks after its answer. They are counted, as a
    // time passes before them on a busy machine.
    end: (how: (w: (typeof waiting)[number]) => void) =>
      act(async () => {
        how(waiting.pop()!)
        for (let tick = 0; tick < 5; tick++) await new Promise((resolve) => setTimeout(resolve, 0))
      }),
  }
}

function Plans({ read, of = "a", labelled = false }: { read: (of: string) => Promise<string[]>; of?: string; labelled?: boolean }) {
  const plans = useQuery({ queryKey: ["plans", of], queryFn: () => read(of) })
  const body = (
    <>
      <ReadState what="the plans" read={plans} />
      {plans.data !== undefined && <ul aria-label="Plans">{plans.data.map((p) => <li key={p}>{p}</li>)}</ul>}
    </>
  )
  return (
    <>
      <h1>Backups</h1>
      <section>
        <h2>Repository</h2>
      </section>
      {labelled ? <section aria-label="Plans of web-1">{body}</section> : body}
    </>
  )
}

const retry = () => screen.getByRole<HTMLButtonElement>("button", { name: "Retry" })
const plansKey = { queryKey: ["plans", "a"] }

describe("ReadState", () => {
  test.each([
    ["the first read failed", false],
    ["a later read failed", true],
  ])("when %s, Retry shows that it works, asks once and keeps the focus until the read went through", async (_, answered) => {
    const { waiting, read, end } = held<string[]>()
    const { client } = renderWithProviders(<Plans read={read} />)
    expect(screen.getByRole("status", { name: "Loading the plans" })).toBeTruthy()
    if (answered) {
      await end((w) => w.resolve(["daily"]))
      act(() => void client.invalidateQueries(plansKey))
    }
    await end((w) => w.reject(busy))
    const alert = screen.getByRole("alert")
    expect(within(alert).getByText(FAILED)).toBeTruthy()

    const user = userEvent.setup()
    const button = retry()
    button.focus()
    await user.keyboard("{Enter}")
    expect([button.getAttribute("aria-busy"), button.isConnected, alert.isConnected]).toEqual(["true", true, true])
    expect(screen.queryByRole("status", { name: "Loading the plans" })).toBeNull()
    await user.keyboard("{Enter}")
    expect(waiting).toHaveLength(1)
    await end((w) => w.reject(busy))
    expect([button.getAttribute("aria-busy"), document.activeElement === button]).toEqual(["false", true])

    await user.keyboard("{Enter}")
    await end((w) => w.resolve(["daily", "weekly"]))
    expect(await screen.findByText("weekly")).toBeTruthy()
    expect(screen.queryByRole("alert")).toBeNull()
    // The heading above it, not that of the section before.
    await waitFor(() => expect(focusedName()).toBe("Backups"))
  })

  test("the labelled group around it takes the focus before a heading does", async () => {
    const { read, end } = held<string[]>()
    renderWithProviders(<Plans read={read} labelled />)
    await end((w) => w.reject(busy))
    retry().focus()
    await userEvent.setup().keyboard("{Enter}")
    await end((w) => w.resolve(["daily"]))
    await waitFor(() => expect(focusedName()).toBe("Plans of web-1"))
  })

  test.each(["Elsewhere", ""])("a poll that goes through leaves the focus on %j alone", async (name) => {
    const { read, end } = held<string[]>()
    const { client } = renderWithProviders(<><button>Elsewhere</button><Plans read={read} /></>)
    await end((w) => w.reject(busy))
    if (name !== "") screen.getByRole("button", { name }).focus()
    act(() => void client.invalidateQueries(plansKey))
    await end((w) => w.resolve(["daily"]))
    await screen.findByText("daily")
    expect(focusedName()).toBe(name)
  })

  test("what Retry finds again is a new text, which is read out, and what a poll finds is not", async () => {
    const { read, end } = held<string[]>()
    const { client } = renderWithProviders(<Plans read={read} />)
    await end((w) => w.reject(busy))
    const [alert, text] = [screen.getByRole("alert"), screen.getByText(FAILED)]
    act(() => void client.invalidateQueries(plansKey))
    await end((w) => w.reject(busy))
    expect(screen.getByText(FAILED)).toBe(text)
    await userEvent.setup().click(retry())
    await end((w) => w.reject(busy))
    await waitFor(() => expect(text.isConnected).toBe(false))
    expect([alert.isConnected, within(alert).queryByText(FAILED) !== null]).toEqual([true, true])
  })

  test("a failure is not taken for that of another read", async () => {
    const { read, end } = held<string[]>()
    function Two() {
      const [of, setOf] = useState("a")
      return (
        <>
          <button onClick={() => setOf(of === "a" ? "b" : "a")}>Other</button>
          <Plans read={read} of={of} />
        </>
      )
    }
    renderWithProviders(<Two />)
    const user = userEvent.setup()
    await end((w) => w.reject(busy))
    await screen.findByText(FAILED)
    await user.click(screen.getByRole("button", { name: "Other" }))
    expect(screen.queryByRole("alert")).toBeNull()
    expect(screen.getByRole("status", { name: "Loading the plans" })).toBeTruthy()
  })
})

describe("the foot of a list read by pages", () => {
  function Pages({ read }: { read: () => Promise<{ names: string[]; next?: number }> }) {
    const list = useInfiniteQuery({ queryKey: ["names"], queryFn: read, initialPageParam: 0, getNextPageParam: (last) => last.next })
    const names = list.data?.pages.flatMap((p) => p.names) ?? []
    return (
      <>
        <ul>{names.map((n) => <li key={n}>{n}</li>)}</ul>
        <MorePages shown={names.length} thing="snapshots" list={list} />
      </>
    )
  }

  test("the button keeps the focus while pages follow or fail, and the text beside it takes it after the last", async () => {
    const { waiting, read, end } = held<{ names: string[]; next?: number }>()
    renderWithProviders(<Pages read={read} />)
    expect(screen.queryByText(/^Showing/)).toBeNull()
    await end((w) => w.resolve({ names: ["a", "b"], next: 1 }))
    const button = await screen.findByRole("button", { name: "Show more" })
    expect(screen.getByText("Showing 2 snapshots")).toBeTruthy()
    const user = userEvent.setup()
    button.focus()
    const press = async (how: Parameters<typeof end>[0]) => {
      await user.keyboard("{Enter}")
      await waitFor(() => expect(button.getAttribute("aria-busy")).toBe("true"))
      await user.keyboard("{Enter}")
      expect(waiting).toHaveLength(1)
      await end(how)
    }
    await press((w) => w.reject(busy))
    const failed = await screen.findByText("Couldn't load more snapshots: the host is busy")
    expect([focusedName(), document.activeElement === button]).toEqual(["Retry", true])
    await press((w) => w.reject(busy))
    await waitFor(() => expect(failed.isConnected).toBe(false))
    expect(screen.getByRole("alert").textContent).toBe("Couldn't load more snapshots: the host is busy")
    await press((w) => w.resolve({ names: ["c"], next: 2 }))
    await screen.findByText("Showing 3 snapshots")
    expect([focusedName(), document.activeElement === button, screen.queryByRole("alert")]).toEqual(["Show more", true, null])
    await press((w) => w.resolve({ names: ["d"] }))
    const all = await screen.findByText("Showing all 4 snapshots")
    expect(button.isConnected).toBe(false)
    await waitFor(() => expect(document.activeElement).toBe(all))
  })

  test("a list that fits on one page has no foot", async () => {
    const { read, end } = held<{ names: string[] }>()
    renderWithProviders(<Pages read={read} />)
    await end((w) => w.resolve({ names: ["a"] }))
    await screen.findByText("a")
    expect(screen.queryByText(/^Showing/)).toBeNull()
  })

  test("a list whose length is known says how many of how many, as a status, also after its last page", async () => {
    function Records() {
      const [shown, setShown] = useState(100)
      return <ShowMore shown={shown} of={171} thing="records" more={shown < 171} onMore={() => setShown(171)} />
    }
    renderWithProviders(<Records />)
    const line = screen.getByText("Showing 100 of 171 records")
    expect(line.getAttribute("role")).toBe("status")
    const button = screen.getByRole("button", { name: "Show more" })
    button.focus()
    await userEvent.setup().keyboard("{Enter}")
    expect([line.isConnected, line.textContent, button.isConnected]).toEqual([true, "Showing 171 of 171 records", false])
    await waitFor(() => expect(document.activeElement).toBe(line))
  })

  test("an end that comes without a press leaves the focus alone", async () => {
    const { rerender } = renderWithProviders(<ShowMore shown={10} thing="runs" more onMore={() => {}} />)
    expect(screen.getByRole("button", { name: "Show more" })).toBeTruthy()
    rerender(<ShowMore shown={12} thing="runs" more={false} onMore={() => {}} />)
    expect(screen.getByText("Showing all 12 runs")).toBeTruthy()
    await act(() => Promise.resolve())
    expect(document.activeElement).toBe(document.body)
  })
})
