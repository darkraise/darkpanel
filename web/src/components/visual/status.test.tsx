import { render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { MemoryRouter } from "react-router"
import { expect, test } from "vitest"
import { expectNoAxeViolations } from "@/test/a11y"
import { StatusDot } from "./status-dot"
import { StatusPill } from "./status-pill"
import { StatTile } from "./stat-tile"
import { Fact } from "./fact"
import { NotInstalled } from "./empty"
import { InfoTip } from "./info-tip"
import { SectionHeader } from "./section-header"
import { ModuleIcon } from "./module-icon"
import { Server } from "lucide-react"

test("A6: a status is an icon and a label, never colour alone", () => {
  render(<><StatusDot status="error" label="Offline" /><StatusPill status="ok" label="Running" /></>)
  expect(screen.getByRole("img", { name: "Offline" })).toBeTruthy()
  expect(screen.getByText("Running")).toBeTruthy()
  expect(document.querySelector("[data-status=ok] svg")).not.toBeNull()
})

test("spec 2 Accessibility: a live status pill announces changes through a live region", () => {
  render(<StatusPill status="info" label="Rebooting" live />)
  expect(screen.getByRole("status").textContent).toContain("Rebooting")
})

test("A6: a stat tile exposes its figure and caption", () => {
  render(<StatTile icon={Server} figure="12" caption="Upgradable" />)
  expect(screen.getByRole("group", { name: "Upgradable: 12" })).toBeTruthy()
})

test("A6: an info tip opens on focus and names its content", async () => {
  render(<InfoTip label="Why held">Held by apt-mark</InfoTip>)
  await userEvent.tab()
  expect(await screen.findByText("Held by apt-mark")).toBeTruthy()
})

test("A6: an info tip toggles on a tap, for touch screens", async () => {
  render(<InfoTip label="Why held">Held by apt-mark</InfoTip>)
  await userEvent.click(screen.getByRole("button", { name: "Why held" }))
  expect(await screen.findByText("Held by apt-mark")).toBeTruthy()
})

test("A6: the section header renders its title as a heading, and every module has an icon", () => {
  render(<><SectionHeader title="System" status={{ status: "warn", label: "Reboot needed" }} />{["hostinfo", "firewall", "docker", "tailscale", "tailnet", "derp", "npm", "cloudflare", "panel", "system"].map((m) => <ModuleIcon key={m} module={m} />)}</>)
  expect(screen.getByRole("heading", { name: "System" })).toBeTruthy()
  expect(document.querySelectorAll("[data-module-icon] svg")).toHaveLength(10)
})

test("A6: no axe violation in light and dark", async () => {
  for (const mode of ["light", "dark"]) {
    document.documentElement.className = mode
    const { container, unmount } = render(<><StatusPill status="warn" label="Pending" /><StatTile icon={Server} figure="3" caption="Hosts" /></>)
    await expectNoAxeViolations(container)
    unmount()
  }
})

test("X3: a secret fact keeps its value out of every attribute", () => {
  const { container } = render(<Fact label="Password" value="s3cret-value" mono secret />)
  expect(container.textContent).toContain("s3cret-value")
  for (const el of container.querySelectorAll("*")) for (const a of el.attributes) expect(a.value).not.toContain("s3cret-value")
})

test("a page's header holds the way back, its title, status, line and actions", async () => {
  const { container } = render(
    <MemoryRouter>
      <SectionHeader level={1} icon={Server} title="Jobs" status={{ status: "ok", label: "3 on" }} description="Commands that run on a schedule." breadcrumbs={[{ label: "Hosts", to: "/" }, { label: "web-1", to: "/hosts/h1" }]} actions={<button type="button">Add job</button>} />
    </MemoryRouter>,
  )
  expect(screen.getByRole("heading", { level: 1, name: "Jobs" })).toBeTruthy()
  expect(within(screen.getByRole("navigation", { name: "Breadcrumb" })).getAllByRole("link").map((a) => [a.textContent, a.getAttribute("href")])).toEqual([["Hosts", "/"], ["web-1", "/hosts/h1"]])
  for (const text of ["3 on", "Commands that run on a schedule.", "Add job"]) expect(screen.getByText(text)).toBeTruthy()
  await expectNoAxeViolations(container)
})

test("a missing program is told in one way, below a heading that keeps the order", async () => {
  const { container } = render(<><h1>web-1</h1><NotInstalled icon={Server} name="Tailscale" heading="Tailscale" description="It joins this host to a tailnet." action={<button type="button">Install Tailscale</button>} /></>)
  expect(screen.getByRole("heading", { level: 3, name: "Tailscale is not installed" })).toBeTruthy()
  expect(screen.getByRole("button", { name: "Install Tailscale" })).toBeTruthy()
  await expectNoAxeViolations(container)
})
