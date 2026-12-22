import { act, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { useInfiniteQuery } from "@tanstack/react-query"
import { describe, expect, test } from "vitest"
import { ApiError } from "@/api/client"
import { focusedName } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import { MorePages, ShowMore } from "./section"

const busy = new ApiError(503, "unavailable", "the host is busy")

// held answers each read only when the test says how it ends.
function held<T>() {
  const waiting: { resolve: (value: T) => void; reject: (error: Error) => void }[] = []
  return {
    waiting,
    read: () => new Promise<T>((resolve, reject) => waiting.push({ resolve, reject })),
    // The query tells the page a tick after its answer.
    end: (how: (w: (typeof waiting)[number]) => void) =>
      act(async () => {
        how(waiting.pop()!)
        await new Promise((resolve) => setTimeout(resolve, 5))
      }),
  }
}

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

  test("an end that comes without a press leaves the focus alone", async () => {
    const { rerender } = renderWithProviders(<ShowMore shown={10} thing="runs" more onMore={() => {}} />)
    expect(screen.getByRole("button", { name: "Show more" })).toBeTruthy()
    rerender(<ShowMore shown={12} thing="runs" more={false} onMore={() => {}} />)
    expect(screen.getByText("Showing all 12 runs")).toBeTruthy()
    await act(() => Promise.resolve())
    expect(document.activeElement).toBe(document.body)
  })
})
