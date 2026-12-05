import { act, fireEvent, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, test, vi } from "vitest"
import { unitsDefault } from "@/modules/m11-fixtures"
import type { TerminalSurface } from "@/modules/console/terminal"
import { TerminalView } from "@/modules/console/terminal-view"
import { ServicesPage } from "@/modules/services/services-page"
import { makePlan, renderWithProviders, stubFetch } from "@/test/utils"

afterEach(() => {
  vi.unstubAllGlobals()
  delete (HTMLElement.prototype as { getAnimations?: unknown }).getAnimations
})

describe("A13: UX-2 the change dialog from a unit's row menu", () => {
  test("A13: with a slow menu close the dialog holds focus, and closing it returns focus to the row menu trigger", async () => {
    Object.defineProperty(HTMLElement.prototype, "getAnimations", {
      value: function (this: HTMLElement) {
        return this.getAttribute("role") === "menu" ? [{ finished: new Promise((r) => setTimeout(r, 250)) }] : []
      },
      configurable: true,
    })
    stubFetch({
      "POST /api/v1/hosts/h1/actions/services.unit.list/v1/read": { body: { output: { units: unitsDefault } } },
      "GET /api/v1/hosts/h1/modules/services/availability": { body: { module: "services", available: true, reason: null, actions: [] } },
      "POST /api/v1/hosts/h1/actions/services.unit.restart/v1/plan": {
        body: makePlan("services.unit.restart", { hostId: "h1", confirmation: "nginx.service" }),
      },
    })
    renderWithProviders(<ServicesPage hostId="h1" />, { hostScope: "admin" })
    const user = userEvent.setup()
    await screen.findByText("nginx.service")
    const trigger = screen.getByRole("button", { name: "Actions for nginx.service" })
    await user.click(trigger)
    await user.click(await screen.findByRole("menuitem", { name: "Restart" }))
    const dialog = await screen.findByRole("dialog")
    await new Promise((r) => setTimeout(r, 450))
    expect(dialog.contains(document.activeElement)).toBe(true)
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    await waitFor(() => expect(document.activeElement).toBe(trigger))
  })
})

class QaSock {
  static all: QaSock[] = []
  readyState = 0
  binaryType = "blob"
  onopen: (() => void) | null = null
  onmessage: ((ev: { data: ArrayBuffer | string }) => void) | null = null
  onclose: ((ev: { code: number; reason: string }) => void) | null = null
  constructor(readonly url: string) {
    QaSock.all.push(this)
  }
  send() {}
  close() {
    this.readyState = 3
  }
}

const surface = (): TerminalSurface => ({
  cols: 100,
  rows: 30,
  write: () => {},
  onData: () => () => {},
  onResize: () => () => {},
  fit: () => {},
  focus: () => {},
  dispose: () => {},
})

function mount(reported: boolean, online: boolean) {
  QaSock.all = []
  stubFetch({ "POST /api/v1/hosts/h1/channels/console/terminal/ticket": { body: { ticket: "T" } } })
  vi.stubGlobal("WebSocket", QaSock)
  renderWithProviders(<TerminalView hostId="h1" hostName="web-1" online={online} reported={reported} openSurface={() => surface()} />)
  return userEvent.setup()
}

describe("A22: UX-3 the terminal's states", () => {
  test("A22: a too-old agent says to update it, asks for no code and offers no reconnect", async () => {
    mount(false, true)
    const alert = await screen.findByRole("alert")
    expect(alert.textContent).toMatch(/update the agent/i)
    expect(screen.queryByLabelText("Authenticator code")).toBeNull()
    expect(screen.queryByRole("button", { name: "Reconnect" })).toBeNull()
  })

  test("A22: while the socket connects the view says it is connecting", async () => {
    const user = mount(true, true)
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await user.click(screen.getByRole("button", { name: "Verify" }))
    await waitFor(() => expect(QaSock.all.length).toBeGreaterThan(0))
    expect(screen.getByText(/connecting/i)).toBeTruthy()
  })

  test("A22: the toolbar names Ctrl+Shift+L", async () => {
    const user = mount(true, true)
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    await user.click(screen.getByRole("button", { name: "Verify" }))
    await waitFor(() => expect(QaSock.all.length).toBeGreaterThan(0))
    act(() => {
      const s = QaSock.all[QaSock.all.length - 1] as QaSock
      s.readyState = 1
      s.onopen?.()
    })
    await screen.findByText("Connected")
    const toolbar = screen.getByRole("toolbar", { name: "Terminal" })
    expect(toolbar.textContent).toContain("Ctrl+Shift+L")
    const inner = document.createElement("textarea")
    screen.getByTestId("terminal-area").appendChild(inner)
    inner.focus()
    fireEvent.keyDown(inner, { key: "L", ctrlKey: true, shiftKey: true })
    expect(document.activeElement).toBe(toolbar)
  })
})
