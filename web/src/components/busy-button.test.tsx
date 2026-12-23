import { useState } from "react"
import { render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { BusyButton } from "./busy-button"

function Form({ onSubmit }: { onSubmit: () => void }) {
  const [busy, setBusy] = useState(false)
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault()
        onSubmit()
        setBusy(true)
      }}
    >
      <input aria-label="Name" />
      <BusyButton type="submit" busy={busy}>
        Save
      </BusyButton>
    </form>
  )
}

// That it keeps the focus only a browser shows: e2e/busy-buttons.pw.ts.
test("a button that works says so, is not disabled and sends its form no second time", async () => {
  const onSubmit = vi.fn()
  render(<Form onSubmit={onSubmit} />)
  const user = userEvent.setup()
  const button = screen.getByRole("button", { name: "Save" })
  const state = () => [button.hasAttribute("disabled"), button.getAttribute("aria-disabled"), button.getAttribute("aria-busy"), button.querySelector("svg") !== null]
  expect(state()).toEqual([false, "false", "false", false])
  await user.click(button)
  expect(state()).toEqual([false, "true", "true", true])
  await user.click(button)
  await user.keyboard("{Enter}")
  await user.type(screen.getByLabelText("Name"), "x{Enter}")
  expect(onSubmit).toHaveBeenCalledTimes(1)
})

test("what opens with it hears its keys, but not while it works or while Enter is held down", async () => {
  const heard: string[] = []
  const menu = (busy: boolean) => (
    <BusyButton
      busy={busy}
      onKeyDown={(event) => {
        if (!event.defaultPrevented) heard.push(event.key)
      }}
    >
      Add
    </BusyButton>
  )
  const { rerender } = render(menu(false))
  screen.getByRole("button", { name: "Add" }).focus()
  const user = userEvent.setup()
  await user.keyboard("{ArrowDown}{Enter>3/}")
  expect(heard).toEqual(["ArrowDown", "Enter"])
  rerender(menu(true))
  await user.keyboard("{ArrowDown}{Enter}")
  expect(heard).toHaveLength(2)
})

test("Enter that is held down presses it once", async () => {
  const onClick = vi.fn()
  render(
    <BusyButton busy={false} onClick={onClick}>
      Apply
    </BusyButton>,
  )
  screen.getByRole("button", { name: "Apply" }).focus()
  const user = userEvent.setup()
  await user.keyboard("{Enter>3/}")
  expect(onClick).toHaveBeenCalledTimes(1)
  await user.keyboard("{Enter}")
  expect(onClick).toHaveBeenCalledTimes(2)
})
