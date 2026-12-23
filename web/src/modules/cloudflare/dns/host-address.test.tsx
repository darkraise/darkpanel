import { useState } from "react"
import { act, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test, vi } from "vitest"
import { expectNoAxeViolations, focusedName } from "@/test/a11y"
import { renderWithProviders } from "@/test/utils"
import { noAddressText, type NoAddress } from "./dns"
import * as fx from "./fixtures"
import { HostAddress, type HostAddressProps } from "./host-address"

function show(first: Partial<HostAddressProps> = {}) {
  const onAsk = vi.fn()
  const onAddress = vi.fn()
  let set: (props: Partial<HostAddressProps>) => void = () => undefined
  function Page() {
    const [props, setProps] = useState(first)
    set = setProps
    return <HostAddress hosts={fx.hosts} value="" onAsk={onAsk} onAddress={onAddress} {...props} />
  }
  return { ...renderWithProviders(<Page />), onAsk, onAddress, next: (props: Partial<HostAddressProps>) => act(() => set(props)) }
}

test("the hosts can be asked for their address, but for one that is offline", async () => {
  const { onAsk, container } = show()
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Use a host's address" }))
  const hosts = await screen.findAllByRole("menuitem")
  expect(hosts.map((h) => [h.textContent, h.getAttribute("aria-disabled") === "true"])).toEqual([["db-1", false], ["vps-1", false], ["web-1", false], ["web-3: Offline", true]])
  await user.click(hosts[3]!)
  expect(onAsk).not.toHaveBeenCalled()
  await user.click(hosts[1]!)
  expect(onAsk.mock.calls).toEqual([[fx.hosts[1]]])
  await expectNoAxeViolations(container)
})

test("while one is asked no other can be", async () => {
  const { onAsk } = show({ asking: "vps-1" })
  await userEvent.click(screen.getByRole("button", { name: "Asking vps-1", busy: true }))
  await waitFor(() => expect(screen.queryByRole("menu")).toBeNull())
  expect(onAsk).not.toHaveBeenCalled()
})

test("a host with several addresses lets choose", async () => {
  const { onAddress, next, container } = show({ value: "203.0.113.7", answered: { host: "vps-1", addresses: ["203.0.113.7", "203.0.113.8"] } })
  const user = userEvent.setup()
  await user.click(screen.getByRole("combobox", { name: "Address of vps-1" }))
  await user.click(await screen.findByRole("option", { name: "203.0.113.8" }))
  expect(onAddress.mock.calls).toEqual([["203.0.113.8"]])
  await expectNoAxeViolations(container)
  next({ value: "203.0.113.7", answered: { host: "vps-1", addresses: ["203.0.113.7"] } })
  expect(screen.queryByRole("combobox")).toBeNull()
})

test("the choice shows an address of the host only, and is there while the field holds another", () => {
  const answered = (...addresses: string[]) => ({ host: "vps-1", addresses })
  const { next } = show({ value: "203.0.113.8", answered: answered("203.0.113.7", "203.0.113.8") })
  const shown = () => screen.queryByRole("combobox", { name: "Address of vps-1" })?.textContent
  expect(shown()).toBe("203.0.113.8")
  next({ value: "198.51.100.9", answered: answered("203.0.113.7", "203.0.113.8") })
  expect(shown()).toBe("Choose an address")
  next({ value: "198.51.100.9", answered: answered("203.0.113.7") })
  expect(shown()).toBe("Choose an address")
  next({ value: "198.51.100.9", answered: answered() })
  expect(shown()).toBeUndefined()
})

test("the keyboard opens the hosts with the first of them marked, but not while one is asked", async () => {
  const { next } = show()
  const user = userEvent.setup()
  for (const key of ["{ArrowDown}", "{Enter}"]) {
    screen.getByRole("button", { name: "Use a host's address" }).focus()
    await user.keyboard(key)
    await waitFor(() => expect(focusedName(), key).toBe("db-1"))
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull())
  }
  next({ asking: "vps-1" })
  screen.getByRole("button", { name: "Asking vps-1" }).focus()
  await user.keyboard("{ArrowDown}{Enter}")
  expect(screen.queryByRole("menu")).toBeNull()
})

test("why there is no address is read out, in a place that was there before", () => {
  const { next, container } = show()
  const said = container.querySelector("p[role=status]")!
  expect(said.textContent).toBe("")
  const why: NoAddress[] = ["none", "old", "unread", "off", "failed"]
  const texts = why.map((w) => {
    next({ trouble: noAddressText(w, "vps-1", "A") })
    return said.textContent
  })
  expect(texts).toEqual([
    "vps-1 has no public IPv4 address of its own. Type the address your provider shows.",
    "vps-1 runs an older Darkpanel that reports no addresses. Update it or type the address.",
    "vps-1 could not read its addresses. Type the address.",
    "Host information is off on vps-1. Type the address.",
    "Reading the addresses of vps-1 failed. Type the address.",
  ])
  expect(noAddressText("none", "vps-1", "AAAA")).toBe("vps-1 has no public IPv6 address of its own. Type the address your provider shows.")
})
