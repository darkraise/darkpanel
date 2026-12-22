import { screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { expectNoAxeViolations } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import { CommandBlock } from "./command-block"

const COMMAND = "sudo sshd -T -C user=root,host=web-1.example.com,addr=203.0.113.1,laddr=203.0.113.10,lport=22 | grep -i permitrootlogin"

function setup() {
  const user = userEvent.setup()
  const { container } = renderWithProviders(<CommandBlock label="Find the setting" text={COMMAND} />)
  return { user, container, block: within(screen.getByRole("group", { name: "Find the setting" })) }
}

test("a command stands as text under what it does, and its button copies it", async () => {
  const { user, container, block } = setup()
  expect(block.getByText(COMMAND)).toBeTruthy()
  await user.click(block.getByRole("button", { name: "Copy: Find the setting" }))
  expect(await navigator.clipboard.readText()).toBe(COMMAND)
  expect(block.queryByRole("alert")).toBeNull()
  await expectNoAxeViolations(container)
})

test("a command wider than a phone wraps, so that it can be read whole", () => {
  const { classList } = setup().block.getByText(COMMAND)
  expect(["whitespace-pre-wrap", "wrap-anywhere"].map((c) => classList.contains(c))).toEqual([true, true])
})

test("a copy that fails is said", async () => {
  const { user, block } = setup()
  vi.spyOn(navigator.clipboard, "writeText").mockRejectedValue(new Error("not allowed"))
  await user.click(block.getByRole("button", { name: "Copy: Find the setting" }))
  expect((await block.findByRole("alert")).textContent).toBe("Copy failed. Select the text and copy it yourself.")
})
