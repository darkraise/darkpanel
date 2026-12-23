import { screen, within } from "@testing-library/react"
import { afterEach, describe, expect, test, vi } from "vitest"
import { App } from "@/app"
import { backendLine } from "@/modules/firewall/docker-backend"
import { dockerStates } from "@/modules/firewall/fixtures"
import { renderWithProviders, stubFetch } from "@/test/utils"

async function open(board: string) {
  stubFetch({ "GET /api/v1/auth/session": { status: 401, body: { type: "about:blank", title: "Authentication required", status: 401, detail: "log in first", code: "auth.required" } } })
  renderWithProviders(<App />, { path: `/__boards/m14-docker?board=${board}` })
  // The boards chunk loads lazily, which takes seconds on a slow CI runner.
  const states = await screen.findAllByRole("region", { name: /^(On iptables|On nftables|Nftables next|Iptables next|Card|Guide|Elsewhere): / }, { timeout: 10_000 })
  return Object.fromEntries(states.map((s) => [within(s).getAllByRole("heading", { level: 2 })[0]!.textContent, s.textContent]))
}

afterEach(() => vi.unstubAllGlobals())

const plain = (text: string) => text.replace(/`/g, "")

describe("the boards of Docker's firewall backend", () => {
  test("every fixture of the card stands on a board, with its line", async () => {
    const cards = Object.values({ ...(await open("iptables")), ...(await open("nftables")), ...(await open("card")) })
    const missing = Object.entries(dockerStates).filter(([, docker]) => {
      const line = backendLine(docker, true)
      return line !== null && !cards.some((text) => text.includes(plain(line.text)))
    })
    expect(missing.map(([state]) => state)).toEqual([])
    expect(cards).toHaveLength(37)
  }, 30_000)

  test("the guide is drawn in both directions, and where no step is given", async () => {
    const guide = await open("guide")
    const says: Record<string, string> = {
      "Guide: to nftables": "Prepare now",
      "Guide: a later file turns forwarding off": "/etc/sysctl.d/99-sysctl.conf turns it off again at boot.",
      "Guide: Docker reads another file": "in /etc/docker/other.json, then check the file.",
      "Guide: the table is not loaded at boot": "Prepare now",
      "Guide: prepared": "To stay on iptables, take",
      "Guide: Docker does not answer after the restart": "Docker does not answer. If that does not end, read why",
      "Guide: Darkpanel changes its rules": "Darkpanel is changing its rules",
      "Guide: on nftables": 'This page then says "Docker uses nftables".Fine',
      "Guide: back to iptables": 'Set "firewall-backend" to "iptables"',
      "Guide: Docker does not start": 'Set "firewall-backend" to "iptables"',
      "Guide: the integration is off": "Turn on UFW and the integration first.",
      "Guide: UFW is off": "Turn on UFW and the integration first.",
      "Guide: an old Docker": "Update Docker",
      "Guide: beside a foreign table": "Another program's nftables table is loaded",
      "Guide: named on a host that should not move": "To stay on iptables, take",
      "Guide: the way out of an unsupported host": "Published ports are open to everyone after the change",
      "Guide: a viewer": "Turn forwarding on, now and at boot.",
    }
    expect(Object.keys(guide)).toEqual(Object.keys(says))
    for (const [state, text] of Object.entries(says)) expect(guide[state], state).toContain(text)
    expect(guide["Guide: a viewer"]).not.toContain("Prepare now")
  }, 20_000)

  test("the other pages have their states", async () => {
    const others = await open("others")
    expect(Object.keys(others)).toHaveLength(11)
    expect(others["Elsewhere: Nginx Proxy Manager, ports open"]).toContain("Over IPv6 UFW closes them")
    expect(others["Elsewhere: the exposure of a host that cannot be judged"]).not.toContain("No listening ports")
    expect(others["Elsewhere: Nginx Proxy Manager, some ports open"]).toContain("UFW opens 80 and 443 only where a rule says so")
    expect(others["Elsewhere: removing Docker closes ports without a rule"]).toContain("Ports close unless a UFW rule opens them")
  }, 20_000)
})
