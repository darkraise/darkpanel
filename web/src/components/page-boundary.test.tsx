import { lazy, Suspense } from "react"
import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Link, Route, Routes } from "react-router"
import { afterEach, beforeEach, expect, test, vi } from "vitest"
import { renderWithProviders } from "@/test/utils"
import { PageBoundary } from "./page-boundary"

const page = (entry: string) => `<!doctype html><script type="module" crossorigin src="/assets/${entry}"></script>`

function renderFailing(error: Error) {
  const reload = vi.fn()
  const Broken = lazy(() => Promise.reject(error))
  const view = renderWithProviders(
    <>
      <nav>
        <Link to="/other">Other</Link>
      </nav>
      <PageBoundary reload={reload}>
        <Suspense fallback={null}>
          <Routes>
            <Route path="/" element={<Broken />} />
            <Route path="/other" element={<p>Other page</p>} />
          </Routes>
        </Suspense>
      </PageBoundary>
    </>,
    { path: "/" },
  )
  return { reload, ...view }
}

const gone = new TypeError("Failed to fetch dynamically imported module: https://panel/assets/routes-a.js")

beforeEach(() => {
  vi.spyOn(console, "error").mockImplementation(() => undefined)
  document.head.innerHTML = '<script type="module" src="/assets/index-old.js"></script>'
})

afterEach(() => {
  vi.restoreAllMocks()
  sessionStorage.clear()
  document.head.innerHTML = ""
})

test("a page whose code file does not come says so, keeps the menu, and another page still opens", async () => {
  vi.stubGlobal("fetch", vi.fn(() => Promise.reject(new TypeError("Failed to fetch"))))
  const { reload } = renderFailing(gone)
  expect((await screen.findByRole("alert")).textContent).toContain("This page could not be loaded")
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Reload" }))
  expect(reload).toHaveBeenCalledTimes(1)
  await user.click(screen.getByRole("link", { name: "Other" }))
  await screen.findByText("Other page")
})

test("a new version of the page is loaded once, and the same version never again", async () => {
  const fetched = vi.fn(() => Promise.resolve(new Response(page("index-new.js"))))
  vi.stubGlobal("fetch", fetched)
  const first = renderFailing(gone)
  await waitFor(() => expect(first.reload).toHaveBeenCalledTimes(1))
  first.unmount()

  const second = renderFailing(gone)
  await screen.findByRole("alert")
  await waitFor(() => expect(fetched).toHaveBeenCalledTimes(2))
  await fetched.mock.results[1]?.value
  await new Promise((resolve) => setTimeout(resolve))
  expect(second.reload).not.toHaveBeenCalled()
})

test("a page that fails while the version is the same is not reloaded by itself", async () => {
  const fetched = vi.fn(() => Promise.resolve(new Response(page("index-old.js"))))
  vi.stubGlobal("fetch", fetched)
  const { reload } = renderFailing(gone)
  await screen.findByRole("alert")
  await waitFor(() => expect(fetched).toHaveBeenCalledTimes(1))
  await new Promise((resolve) => setTimeout(resolve))
  expect(reload).not.toHaveBeenCalled()
})

test("a fault in the page's own code says that the page stopped working", async () => {
  const fetched = vi.fn()
  vi.stubGlobal("fetch", fetched)
  renderFailing(new Error("x is undefined"))
  expect((await screen.findByRole("alert")).textContent).toContain("This page stopped working")
  expect(fetched).not.toHaveBeenCalled()
})
