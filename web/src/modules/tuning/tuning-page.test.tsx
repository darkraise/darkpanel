import { screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { swapDefault, swapUnsupported, sysctlDefault } from "@/modules/m11-fixtures"
import { makePlan, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { TuningPage } from "./tuning-page"

const BASE = "POST /api/v1/hosts/h1/actions"
const ok = (output: unknown): StubResponse => ({ body: { output } })
const refused = (detail: string): StubResponse => ({ status: 422, body: { type: "about:blank", title: detail, status: 422, detail, code: "request.invalid_input" } })
const firewallOwned = { ...sysctlDefault, keys: sysctlDefault.keys.map((k) => (k.owner === "docker" ? { ...k, owner: "firewall" } : k)) }

function render(routes: Record<string, StubHandler> = {}, { swap = swapDefault as object, sysctl = firewallOwned as object, scope = "admin" as Scope } = {}) {
  const calls = stubFetch({
    [`${BASE}/tuning.swap.get/v1/read`]: ok(swap),
    [`${BASE}/tuning.sysctl.get/v1/read`]: ok(sysctl),
    "GET /api/v1/hosts/h1/modules/tuning/availability": { body: { module: "tuning", available: true, reason: null, actions: [] } },
    ...routes,
  })
  renderWithProviders(<TuningPage hostId="h1" />, { hostScope: scope })
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe("tuning flows", () => {
  test("vm.swappiness=300 is refused inline with the range, and Review changes waits", async () => {
    render()
    const user = userEvent.setup()
    const field = await screen.findByLabelText("vm.swappiness at boot")
    await user.clear(field)
    await user.type(field, "300")
    expect(screen.getByText("Use 0 to 200")).toBeTruthy()
    expect(field.getAttribute("aria-invalid")).toBe("true")
    expect(screen.getByRole("button", { name: "Review changes" })).toHaveProperty("disabled", true)
    await user.clear(field)
    await user.type(field, "20")
    expect(screen.queryByText("Use 0 to 200")).toBeNull()
    expect(screen.getByRole("button", { name: "Review changes" })).toHaveProperty("disabled", false)
  })

  test("a firewall-owned key shows Managed by firewall and no input", async () => {
    render()
    expect(await screen.findByText("Managed by firewall")).toBeTruthy()
    expect(screen.queryByLabelText("net.ipv4.ip_forward at boot")).toBeNull()
  })

  test("a key a later file sets shows the boot-override warning naming it", async () => {
    render()
    expect(await screen.findByText("/etc/sysctl.d/99-zzz-local.conf sets it later at boot and wins")).toBeTruthy()
  })

  test("a port range whose ends are equal is refused inline, as the agent refuses it", async () => {
    render()
    const user = userEvent.setup()
    await user.type(await screen.findByLabelText("net.ipv4.ip_local_port_range at boot"), "30000 30000")
    expect(await screen.findByText(/^Use two different ports from/)).toBeTruthy()
  })

  test("one Review changes button plans every changed key in one revertible change", async () => {
    const plans: unknown[] = []
    render({
      [`${BASE}/tuning.sysctl.apply/v1/plan`]: (c) => {
        plans.push(c.body)
        return { body: makePlan("tuning.sysctl.apply", { hostId: "h1" }) }
      },
    })
    const user = userEvent.setup()
    await user.type(await screen.findByLabelText("net.core.somaxconn at boot"), "8192")
    await user.type(screen.getByLabelText("net.ipv4.ip_local_port_range at boot"), "10000   65000")
    await user.type(screen.getByLabelText("net.ipv4.tcp_congestion_control at boot"), "bbr")
    expect(screen.getByText("3 changed")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "Review changes" }))
    expect(await screen.findByRole("dialog", { name: "Set 3 kernel parameters" })).toBeTruthy()
    await screen.findByRole("button", { name: "Apply" })
    // Revertible: the dialog asks how long until the change reverts.
    expect(screen.getByLabelText("Revert after (seconds)")).toBeTruthy()
    expect(plans).toHaveLength(1)
    const body = plans[0] as { input: { values: Record<string, string> }; confirmTimeoutSeconds?: number }
    expect(body.input.values).toEqual({
      "vm.swappiness": "10",
      "net.core.somaxconn": "8192",
      "net.ipv4.ip_local_port_range": "10000 65000",
      "net.ipv4.tcp_congestion_control": "bbr",
    })
  })

  test("swap remove refused shows the guard text", async () => {
    const guard = "/darkpanel.swap holds 900 MiB of swapped memory, more than the 700 MiB available less 256 MiB; free memory first"
    render({ [`${BASE}/tuning.swap.remove/v1/plan`]: refused(guard) })
    await userEvent.setup().click(await screen.findByRole("button", { name: "Remove" }))
    const dialog = await screen.findByRole("dialog", { name: "Remove the swap file" })
    expect(await within(dialog).findByText(guard)).toBeTruthy()
  })

  test("a resize outside the free space is refused inline; a valid one plans tuning.swap.resize", async () => {
    const plans: unknown[] = []
    render({
      [`${BASE}/tuning.swap.resize/v1/plan`]: (c) => {
        plans.push(c.body)
        return { body: makePlan("tuning.swap.resize", { hostId: "h1" }) }
      },
    })
    const user = userEvent.setup()
    const size = await screen.findByLabelText("/darkpanel.swap size (MiB)")
    expect(size).toHaveProperty("value", "1024")
    await user.clear(size)
    await user.type(size, "100")
    expect(screen.getByText("Use 256 to 38912 MiB")).toBeTruthy()
    await user.clear(size)
    await user.type(size, "2048{Enter}")
    await screen.findByRole("button", { name: "Apply" })
    expect(plans).toEqual([{ input: { sizeMiB: 2048 } }])
  })

  test("a btrfs root shows the swap file unavailable with btrfs, and no swap actions", async () => {
    render({}, { swap: swapUnsupported })
    expect(await screen.findByText(/btrfs/)).toBeTruthy()
    expect(screen.queryByRole("button", { name: "Create swap file" })).toBeNull()
    expect(screen.queryByRole("button", { name: "Remove" })).toBeNull()
    expect(screen.getByRole("progressbar", { name: "/dev/sda3 used" })).toBeTruthy()
  })

  test("a swap file that is off in a container can only be removed", async () => {
    const off = { path: "/darkpanel.swap", type: "file", size: 256 * 1024 * 1024, used: 0, darkpanel: true, off: true }
    render({}, { swap: { ...swapDefault, swaps: [off], unavailable: "this host is a container, which cannot turn swap on" } })
    expect(await screen.findByText("Off, 256 MiB on the disk")).toBeTruthy()
    expect(screen.getByRole("button", { name: "Remove" })).toBeTruthy()
    expect(screen.queryByRole("button", { name: "Resize" })).toBeNull()
  })

  test("parameters that cannot be set here are folded away, with each reason said once", async () => {
    const around = (key: string) => ({ key, kind: "integer", min: "0", max: "200", live: "60", unavailable: `${key} is set on the machine around this container.` })
    const keys = [around("vm.swappiness"), { key: "net.core.somaxconn", kind: "integer", min: "1", max: "65535", live: "4096" }, around("vm.dirty_ratio"), { key: "fs.odd", live: "", unavailable: "Not in this kernel" }]
    render({}, { sysctl: { ...sysctlDefault, keys } })
    const table = await screen.findByRole("table", { name: "Kernel parameters" })
    expect(within(table).getAllByRole("row")).toHaveLength(2)
    expect(within(table).getByLabelText("net.core.somaxconn at boot")).toBeTruthy()
    expect(screen.queryByText("vm.swappiness")).toBeNull()
    await userEvent.setup().click(screen.getByRole("button", { name: "3 parameters cannot be set here" }))
    expect(screen.getAllByText("It is set on the machine around this container.")).toHaveLength(1)
    expect(screen.getByText("Not in this kernel")).toBeTruthy()
    expect(screen.getAllByRole("definition").map((d) => d.textContent)).toEqual(["60", "60", ""])
  })

  test("a host where no parameter can be set has no table and nothing to review", async () => {
    render({}, { sysctl: { ...sysctlDefault, keys: [{ key: "vm.swappiness", live: "60", unavailable: "vm.swappiness is set on the machine around this container." }] } })
    expect(await screen.findByRole("button", { name: "1 parameter cannot be set here" })).toBeTruthy()
    expect(screen.queryByRole("table")).toBeNull()
    expect(screen.queryByRole("button", { name: "Review changes" })).toBeNull()
  })

  test("a viewer sees the values without inputs or actions", async () => {
    render({}, { scope: "read" })
    await screen.findByRole("table", { name: "Kernel parameters" })
    expect(screen.queryByRole("textbox")).toBeNull()
    expect(screen.queryByRole("button", { name: "Review changes" })).toBeNull()
    expect(screen.queryByRole("button", { name: "Resize" })).toBeNull()
  })
})
