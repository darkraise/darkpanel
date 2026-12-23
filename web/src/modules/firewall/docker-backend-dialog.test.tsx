import { Route, Routes, useNavigate, useParams } from "react-router"
import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { renderWithProviders, stubFetch } from "@/test/utils"
import { DockerPanel } from "./docker-panel"
import { dockerStates, fwDocker, fwSnapshot, fwStatus } from "./fixtures"
import FirewallRoutes from "./routes"
import type { DockerStatus } from "./types"

const GUIDE = "Change Docker's firewall backend"

afterEach(() => {
  vi.useRealTimers()
})

// open shows the guide of a host that answers what host.docker holds.
async function open(docker: DockerStatus, { ufwOn = true, hostScope }: { ufwOn?: boolean; hostScope?: Scope } = {}) {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  const host = { docker }
  const calls = stubFetch({ "GET /api/v1/hosts/h1/resources/firewall/docker": () => ({ body: host.docker }) })
  renderWithProviders(<DockerPanel hostId="h1" ufwOn={ufwOn} />, { hostScope })
  const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
  await user.click(await screen.findByRole("button", { name: "How to change the backend" }))
  const guide = await screen.findByRole("dialog", { name: GUIDE })
  // The first list is that of the steps. One for the way back can follow.
  const steps = () => within(within(guide).getAllByRole("list")[0]!).getAllByRole("listitem")
  return { host, user, guide, steps, reads: () => calls.length }
}

test("the steps to nftables name what this host lacks and wait for the table", async () => {
  const { guide, steps } = await open(dockerStates.nextNftables)
  const [forwarding, set, wait, restart, done] = steps().map((li) => li.textContent)
  expect(forwarding).toContain("'net.ipv6.conf.eth0.accept_ra = 2' 'net/ipv6/conf/eth0.100/accept_ra = 2' 'net.ipv4.ip_forward = 1' 'net.ipv6.conf.default.forwarding = 1'")
  expect(set).toContain('Set "firewall-backend" to "nftables" in /etc/docker/daemon.json, then check the file.')
  expect(set).toContain("sudo dockerd --validate --config-file=/etc/docker/daemon.json")
  expect(wait).toContain('Wait until this page says "Prepared for nftables", at most 5 minutes.')
  expect(restart).toContain("sudo systemctl restart docker")
  expect(done).toBe('This page then says "Docker uses nftables".')
  expect(within(guide).queryByText("Fine")).toBeNull()
  expect(within(guide).getByRole("button", { name: "Prepare now" }).hasAttribute("disabled")).toBe(false)
})

test("a step that is done says so, and nothing can be prepared before the backend is set", async () => {
  const { guide, steps } = await open(dockerStates.pinned)
  expect(steps()[0]!.textContent).toBe("Turn forwarding on, now and at boot. Docker does not start without it.Fine")
  expect(within(guide).getByRole("button", { name: "Prepare now" }).hasAttribute("disabled")).toBe(true)
})

test("the steps back to iptables begin with the file that names the backend", async () => {
  const { steps } = await open({ ...dockerStates.nftables, backend: { ...dockerStates.nftables.backend, setIn: "/etc/systemd/system/docker.service.d/override.conf" } as DockerStatus["backend"] })
  const [set, restart, done] = steps().map((li) => li.textContent)
  expect(set).toContain('Set "firewall-backend" to "iptables" in /etc/systemd/system/docker.service.d/override.conf')
  expect(set).toContain("sudo systemctl daemon-reload")
  expect(restart).toContain("Restart Docker. Containers have no connections for up to a minute.")
  expect(done).toBe('This page then says "Docker uses iptables".')
})

test("the step on iptables is done once Darkpanel's table is gone, but not where UFW is off", async () => {
  const back = { ...dockerStates.pinned, backend: { ...dockerStates.pinned.backend!, table: "loaded" as const } }
  const { host, steps } = await open(dockerStates.nftables)
  host.docker = back
  await vi.advanceTimersByTimeAsync(5000)
  expect(steps()[2]!.textContent).toContain("Darkpanel is changing its rules")
  host.docker = dockerStates.pinned
  await vi.advanceTimersByTimeAsync(5000)
  expect(steps()[2]!.textContent).toBe('This page then says "Docker uses iptables".Fine')
})

test("the first step names the file that turns forwarding off again, and offers no command that does not help", async () => {
  const { steps } = await open(dockerStates.offAtBoot)
  expect(steps()[0]!.textContent).toBe("Turn forwarding on, now and at boot. Docker does not start without it./etc/sysctl.d/99-sysctl.conf turns it off again at boot. Change it there.")
})

test("the second step names the file that Docker reads, or the option when it reads none", async () => {
  const { steps, host } = await open(dockerStates.otherFile)
  expect(steps()[1]!.textContent).toContain('Set "firewall-backend" to "nftables" in /etc/docker/other.json')
  host.docker = { ...dockerStates.otherFile, backend: { ...dockerStates.otherFile.backend!, configFile: undefined } }
  await vi.advanceTimersByTimeAsync(5000)
  expect(steps()[1]!.textContent).toContain("Docker is told to read no file. Set the option --firewall-backend=nftables in the unit or drop-in that starts it.")
})

test("while nftables is only named, the guide says how to stay on iptables", async () => {
  const text = 'To stay on iptables, take "firewall-backend" out of /etc/docker/daemon.json again. Docker need not restart.'
  const { guide, host } = await open(dockerStates.prepared)
  expect(within(guide).getByRole("region", { name: "Stay on iptables" }).textContent).toContain(text)
  for (const state of ["nextAgainst", "nextNftablesOff"] as const) {
    host.docker = dockerStates[state]
    await vi.advanceTimersByTimeAsync(5000)
    expect(within(guide).getByRole("region", { name: "Stay on iptables" }).textContent, state).toContain(text)
  }
  host.docker = dockerStates.pinned
  await vi.advanceTimersByTimeAsync(5000)
  expect(within(guide).queryByRole("region")).toBeNull()
})

test.each(["notForwarding", "notStarting"] as const)("a Docker that does not start keeps the guide, which leads to iptables: %s", async (state) => {
  const { steps } = await open({ ...dockerStates[state], enabled: false })
  expect(steps().map((li) => li.textContent.endsWith("Fine"))).toEqual([false, false, false])
  expect(steps()[0]!.textContent).toContain('Set "firewall-backend" to "iptables" in /etc/docker/daemon.json')
  const other = "Take it out of /etc/systemd/system/docker.service.d/override.conf: Docker does not start with both. Then run sudo systemctl daemon-reload."
  expect(steps()[0]!.textContent.includes(other)).toBe(state === "notStarting")
})

const FIRST = "Turn on UFW and the integration first. Without both, Darkpanel does not protect published ports after the change."

test.each<[what: string, docker: DockerStatus, ufwOn: boolean, text: string]>([
  ["the integration off", dockerStates.off, true, FIRST],
  ["UFW off", dockerStates.pinned, false, FIRST],
  ["the integration off on nftables", dockerStates.nftablesOff, true, FIRST],
  ["an old Docker", dockerStates.oldDocker, true, "Docker 29.10.0 or later is needed, and this host has 28.5.1"],
  ["a foreign table", dockerStates.foreignTable, true, "Another program's nftables table is loaded (inet mine). Darkpanel would close every published port, and containers would have no connections."],
])("with %s a text stands in place of the steps", async (_, docker, ufwOn, text) => {
  const { guide } = await open(docker, { ufwOn })
  expect(within(guide).getByText(text)).toBeTruthy()
  expect(within(guide).queryByText(/^Restart Docker\./)).toBeNull()
  const link = within(guide).queryByRole("link", { name: "Update Docker" })
  expect(link?.getAttribute("href")).toBe(docker === dockerStates.oldDocker ? "/hosts/h1/system" : undefined)
})

test("a host that cannot turn the integration on has the way back to iptables, with what it opens", async () => {
  const { guide, steps } = await open({ ...dockerStates.unsupported, enabled: false })
  expect(within(guide).getByText("Published ports are open to everyone after the change, until UFW and the integration are on.")).toBeTruthy()
  expect(steps()).toHaveLength(3)
})

test("the open guide follows the host every 5 seconds, through a Docker that restarts, to its last step", async () => {
  const { host, user, guide, steps, reads } = await open(dockerStates.pinned)
  const told = () => steps().map((li) => li.textContent.endsWith("Fine"))
  expect(told()).toEqual([true, false, false, false, false])
  const before = reads()
  await vi.advanceTimersByTimeAsync(5000)
  expect(reads()).toBe(before + 1)

  host.docker = dockerStates.nextNotAtBoot
  await vi.advanceTimersByTimeAsync(5000)
  expect(told(), "a table that the next start would not load").toEqual([true, false, false, false, false])
  host.docker = dockerStates.prepared
  await vi.advanceTimersByTimeAsync(5000)
  expect(told()).toEqual([true, false, true, false, false])
  expect(within(guide).queryByRole("button", { name: "Prepare now" })).toBeNull()
  host.docker = { ...dockerStates.notForwarding, backend: dockerStates.prepared.backend }
  await vi.advanceTimersByTimeAsync(5000)
  expect(screen.getByText("Docker is not available on this host: the Docker daemon is not reachable")).toBeTruthy()
  expect(steps()).toHaveLength(5)
  const back = within(guide).getByRole("region", { name: "When Docker does not start" })
  expect(back.textContent).toContain("sudo journalctl -u docker -n 20 --no-pager")
  expect(within(back).getAllByRole("listitem").map((li) => li.textContent)[0]).toContain('Set "firewall-backend" to "iptables" in /etc/docker/daemon.json')
  host.docker = { ...dockerStates.nftablesClosed, backend: { ...dockerStates.nftablesClosed.backend!, table: "loaded" } }
  await vi.advanceTimersByTimeAsync(5000)
  expect(told(), "Docker is there, and its ports are closed yet").toEqual([true, false, true, false, false])
  expect(steps()[4]!.textContent).toContain("Darkpanel is changing its rules. After a minute, look at the card behind this guide.")
  expect(within(guide).queryByRole("region"), "Docker answers again").toBeNull()
  host.docker = dockerStates.nftables
  await vi.advanceTimersByTimeAsync(5000)
  expect(told()).toEqual([true, false, true, false, true])

  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(document.activeElement, "the button is another one since Docker has restarted").toBe(screen.getByRole("button", { name: "How to change the backend" }))
  const closed = reads()
  await vi.advanceTimersByTimeAsync(30_000)
  expect(reads()).toBe(closed)
  await vi.advanceTimersByTimeAsync(30_000)
  expect(reads()).toBe(closed + 1)
})

test("another host closes the guide", async () => {
  stubFetch(
    Object.fromEntries(
      ["h1", "h2"].flatMap((id) => [
        [`GET /api/v1/hosts/${id}/resources/firewall/status`, { body: fwStatus() }],
        [`GET /api/v1/hosts/${id}/resources/firewall/snapshots`, { body: { snapshots: [fwSnapshot()] } }],
        [`GET /api/v1/hosts/${id}/resources/firewall/docker`, { body: fwDocker() }],
      ]),
    ),
  )
  // As the page of a host has it: one route for all hosts, which stays when the id changes.
  // The other host has been looked at before, so its page is there without a wait.
  function Host() {
    const { hostId = "" } = useParams()
    const go = useNavigate()
    return (
      <>
        <button onClick={() => void go(`/hosts/${hostId === "h1" ? "h2" : "h1"}/firewall`)}>Next host</button>
        <p>{`On ${hostId}`}</p>
        <FirewallRoutes hostId={hostId} />
      </>
    )
  }
  renderWithProviders(<Routes><Route path="/hosts/:hostId/firewall/*" element={<Host />} /></Routes>, { path: "/hosts/h2/firewall" })
  const user = userEvent.setup()
  const opener = () => screen.findByRole("button", { name: "How to change the backend" })
  const next = async (host: string) => {
    screen.getByRole("button", { name: "Next host", hidden: true }).click()
    await screen.findByText(`On ${host}`)
  }
  await opener()
  await next("h1")
  await user.click(await opener())
  await screen.findByRole("dialog", { name: GUIDE })
  await next("h2")
  expect(await opener()).toBeTruthy()
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
})

test("a viewer reads the steps and cannot prepare the host", async () => {
  const { guide, steps } = await open(dockerStates.nextNftables, { hostScope: "read" })
  expect(steps()).toHaveLength(5)
  expect(within(guide).queryByRole("button", { name: "Prepare now" })).toBeNull()
})
