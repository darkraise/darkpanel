import { render, screen, within } from "@testing-library/react"
import { expect, test } from "vitest"
import { expectNoAxeViolations } from "@/test/a11y"
import { amount, swapAmount } from "./figures"
import { Gauge } from "./gauge"
import { UsageBar } from "./usage-bar"
import { StatusDonut } from "./status-donut"
import { ResourceCard } from "./resource-card"
import { Stepper } from "./stepper"
import { Server } from "lucide-react"

test("A6: a gauge and a usage bar expose value and limit as text", () => {
  render(<><Gauge value={6.2} max={8} label="Memory" unit="GiB" /><UsageBar used={41} total={100} label="Disk" unit="GiB" /></>)
  expect(screen.getByRole("img", { name: "Memory: 6.2 of 8 GiB (78%)" })).toBeTruthy()
  expect(screen.getByRole("img", { name: "Disk: 41 of 100 GiB (41%)" })).toBeTruthy()
  screen.getByText("41 / 100 GiB")
})

test("a gauge of bytes works its share out before it rounds", () => {
  const MiB = 2 ** 20
  render(<><Gauge {...amount(50 * MiB, 512 * MiB)} label="Swap" /><Gauge {...amount(50 * MiB, 1024 * MiB)} label="Memory" /></>)
  screen.getByRole("img", { name: "Swap: 50 of 512 MiB (10%)" })
  screen.getByRole("img", { name: "Memory: 0 of 1 GiB (5%)" })
})

test("a swap in use warns only while memory is short too", () => {
  const swap = { totalBytes: 512, freeBytes: 47 }
  const memory = (availableBytes: number) => ({ totalBytes: 1000, availableBytes })
  expect(swapAmount({ swap, memory: memory(780) })).toMatchObject({ pct: 91, full: false })
  expect(swapAmount({ swap, memory: memory(50) }).full).toBe(true)
  expect(swapAmount({ swap: { ...swap, freeBytes: 400 }, memory: memory(50) }).full).toBe(false)
  render(<Gauge value={465} max={512} label="Swap" unit="MiB" full={false} />)
  expect(screen.getByRole("img", { name: "Swap: 465 of 512 MiB (91%)" }).querySelector(".stroke-warning-solid, .lucide-triangle-alert")).toBeNull()
})

test("A6: a gauge clamps an over-limit value and a zero limit", () => {
  render(<><Gauge value={9} max={8} label="Swap" /><Gauge value={0} max={0} label="Empty" /></>)
  screen.getByRole("img", { name: "Swap: 9 of 8 (100%, almost full)" })
  screen.getByRole("img", { name: "Empty: 0 of 0 (0%)" })
})

test("A6: a donut names every segment with its count", () => {
  render(<StatusDonut label="Containers" segments={[{ status: "ok", label: "Running", value: 5 }, { status: "off", label: "Stopped", value: 2 }]} />)
  screen.getByRole("img", { name: "Containers: Running 5, Stopped 2" })
})

test("A6: a resource card shows title, status and its actions", () => {
  render(<ResourceCard icon={Server} title="web-1" status={{ status: "ok", label: "Online" }} actions={<button type="button">Open</button>} />)
  const card = within(screen.getByRole("article", { name: "web-1" }))
  card.getByText("Online")
  card.getByRole("button", { name: "Open" })
})

test("A6: the stepper marks the current and failed step", () => {
  render(<Stepper steps={[{ id: "plan", label: "Plan" }, { id: "confirm", label: "Confirm" }, { id: "apply", label: "Apply" }]} current="apply" failed />)
  const list = screen.getByRole("list", { name: "Progress" })
  expect(within(list).getByText("Apply").closest("li")?.getAttribute("aria-current")).toBe("step")
  expect(within(list).getByText("Apply").closest("li")?.dataset.status).toBe("error")
})

test("A6: graphics pass axe in light and dark", async () => {
  for (const mode of ["light", "dark"]) {
    document.documentElement.className = mode
    const { container, unmount } = render(<><Gauge value={1} max={4} label="Load" /><UsageBar used={1} total={2} label="Swap" /></>)
    await expectNoAxeViolations(container)
    unmount()
  }
})

test("a value near its limit warns by colour, icon and name, and progress does not", () => {
  render(
    <>
      <Gauge value={99} max={100} label="Swap" />
      <Gauge value={90} max={100} label="Memory" />
      <UsageBar used={95} total={100} label="Disk" />
      <UsageBar used={3} total={3} label="Hosts updated" progress />
    </>,
  )
  const drawn = (name: string) => {
    const figure = screen.getByRole("img", { name })
    return [figure.querySelector(".stroke-warning-solid, .bg-warning-solid") !== null, figure.querySelector(".lucide-triangle-alert") !== null]
  }
  expect(drawn("Swap: 99 of 100 (99%, almost full)")).toEqual([true, true])
  expect(drawn("Memory: 90 of 100 (90%)")).toEqual([false, false])
  expect(drawn("Disk: 95 of 100 (95%, almost full)")).toEqual([true, true])
  expect(drawn("Hosts updated: 3 of 3 (100%)")).toEqual([false, false])
})
