import { screen } from "@testing-library/react"
import { expect, test } from "vitest"
import { makeHost, renderWithProviders } from "@/test/utils"
import { AgentTooOld } from "./agent-too-old"

test("an agent that is too old is said, with the way to where it is updated and nothing to turn on", () => {
  renderWithProviders(<AgentTooOld host={makeHost({ id: "h 1" })} />)
  expect(screen.getByRole("heading", { level: 3, name: "This host's agent is too old for the security check" })).toBeTruthy()
  expect(screen.getByRole("link", { name: "Open the overview" }).getAttribute("href")).toBe("/hosts/h%201")
  expect(screen.queryByRole("button")).toBeNull()
})
