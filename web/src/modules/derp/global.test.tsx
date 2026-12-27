import { screen } from "@testing-library/react"
import { Route, Routes } from "react-router"
import { expect, test, vi } from "vitest"
import { renderWithProviders } from "@/test/utils"
import DerpGlobal from "./global"

// The page of derp-page.tsx is replaced by a marker; this file tests the routes.
vi.mock("./derp-page", () => ({ DerpPage: () => <p>derp page</p> }))

function glRender(path: string) {
  return renderWithProviders(
    <Routes>
      <Route path="/derp/*" element={<DerpGlobal />} />
    </Routes>,
    { path },
  )
}

test("/derp shows its page", async () => {
  glRender("/derp")
  expect((await screen.findByText("derp page")).textContent).toBe("derp page")
  expect(screen.queryByText("Page not found")).toBeNull()
})

test("an unknown address shows the not-found state and not the page", async () => {
  glRender("/derp/nowhere")
  expect((await screen.findByText("Page not found")).textContent).toBe("Page not found")
  expect(screen.queryByText("derp page")).toBeNull()
  expect(screen.getAllByRole("link").length).toBeGreaterThan(0)
})
