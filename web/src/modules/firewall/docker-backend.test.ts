import { expect, test } from "vitest"
import { backendLine, forwardingCommand, setBackend } from "./docker-backend"
import { dockerStates, fwBackend, fwDocker } from "./fixtures"
import type { DockerBackend, DockerStatus } from "./types"

interface Host {
  b: DockerBackend
  docker: DockerStatus
  ufw: boolean
}

const CLOSED = "Docker uses nftables. Published ports are closed, containers have no connections."

// The lines in their order: the first that fits is the one that counts.
const ROWS: [text: string | null, button: string | undefined, fits: (host: Host) => boolean][] = [
  ["Docker does not start while IPv4 forwarding is off.", undefined, ({ docker, b }) => !docker.available && (b.strategy === "nftables" || b.next === "nftables") && !b.forwarding.ipv4.now],
  [null, undefined, ({ docker }) => !docker.available],
  ["Docker starts with iptables next. Darkpanel then changes its rules by itself.", undefined, ({ b }) => b.strategy === "nftables" && b.next === "iptables"],
  ["Docker uses nftables. Darkpanel's rules decide who reaches published ports.", undefined, ({ b }) => b.strategy === "nftables" && b.published === "darkpanel"],
  [CLOSED, undefined, ({ b, docker }) => b.strategy === "nftables" && b.published === "closed" && docker.enabled],
  ["Docker uses nftables. UFW closes published ports and cuts containers off.", undefined, ({ b }) => b.strategy === "nftables" && b.published === "closed"],
  ["Docker uses nftables. UFW closes published ports but for those that its own rules open.", undefined, ({ b }) => b.strategy === "nftables" && b.published === "some"],
  ["Docker uses nftables. Published ports are open to everyone.", undefined, ({ b }) => b.strategy === "nftables" && b.published === "open"],
  ["Docker starts with nftables next. Turn on UFW and the integration before that.", undefined, ({ b, docker, ufw }) => b.next === "nftables" && (!docker.enabled || !ufw)],
  ["Docker starts with nftables next. Do not restart the host yet.", "prepare", ({ b }) => b.next === "nftables" && !(b.table === "loaded" && b.tableAtBoot)],
  ["Docker starts with nftables next, and Darkpanel's table is loaded.", undefined, ({ b }) => b.next === "nftables"],
  ["Docker uses iptables, and `/etc/docker/daemon.json` keeps it there.", undefined, ({ b }) => b.pin === "darkpanel" || b.pin === "other"],
  ["Docker uses iptables. Darkpanel cannot keep it there.", undefined, ({ b }) => b.pin === "blocked"],
  ["Nothing keeps Docker on iptables: an update may switch it.", "keep", ({ b, docker }) => b.pin === "unset" && docker.enabled],
  ["Docker uses iptables.", undefined, () => true],
]

const both = [true, false]
// The table that is loaded, and whether the boot loads it.
const TABLES = [[undefined, undefined], ["loaded", true], ["loaded", undefined], ["missing", undefined], ["different", true]] as const
const HOSTS = (["iptables", "nftables"] as const).flatMap((strategy) =>
  (["iptables", "nftables"] as const).flatMap((next) =>
    (["darkpanel", "other", "unset", "blocked", "none"] as const).flatMap((pin) =>
      TABLES.flatMap(([table, tableAtBoot]) =>
        (strategy === "iptables" ? [undefined] : (["darkpanel", "closed", "some", "open"] as const)).flatMap((published) =>
          both.flatMap((enabled) => both.flatMap((ufw) => both.flatMap((available) => both.map((now): Host => {
            const b = fwBackend({ strategy, next, pin, table, tableAtBoot, published, setIn: "/etc/docker/daemon.json", forwarding: { ipv4: { now, atBoot: true } } })
            return { b, ufw, docker: fwDocker({ available, enabled, backend: b }) }
          })))),
        ),
      ),
    ),
  ),
)

test("each combination of backend, setting, table, integration and UFW has the line of the first row that fits", () => {
  const wrong = HOSTS.filter(({ b, docker, ufw }) => {
    const line = backendLine(docker, ufw)
    const [text, button] = ROWS.find(([, , fits]) => fits({ b, docker, ufw }))!
    return (line?.text ?? null) !== text || line?.button !== button
  })
  expect(wrong).toEqual([])
  expect(new Set(HOSTS.map(({ docker, ufw }) => backendLine(docker, ufw)?.text)).size, "every row is reached").toBe(ROWS.length)
  expect(ROWS.filter(([text]) => (text?.length ?? 0) > 90)).toEqual([])
})

test("the command adds only the settings the host lacks, and keeps a learned route before forwarding goes on", () => {
  const on = { now: true, atBoot: true }
  const file = "/etc/sysctl.d/60-docker-forwarding.conf"
  expect(forwardingCommand({ ipv4: on, ipv6: on })).toBeNull()
  expect(forwardingCommand({ ipv4: { now: true, atBoot: false }, ipv6: on })?.text).toBe(`printf '%s\\n' 'net.ipv4.ip_forward = 1' | sudo tee -a ${file} && sudo sysctl -p ${file}`)
  // The agent gives the same command with the issues that it settles.
  const { backend, issues } = dockerStates.nextNftables
  expect(forwardingCommand(backend!.forwarding)?.text).toBe(issues!.find((issue) => issue.reason === "IPv6 forwarding is off.")!.command)
})

test.each([
  [undefined, "/etc/docker/daemon.json", "sudo dockerd --validate --config-file=/etc/docker/daemon.json"],
  ["/etc/docker/other.json", "/etc/docker/other.json", "sudo dockerd --validate --config-file=/etc/docker/other.json"],
  ["/usr/lib/systemd/system/docker.service", "/usr/lib/systemd/system/docker.service", "sudo systemctl daemon-reload"],
])("a backend named in %s is set in that file", (setIn, file, command) => {
  const set = setBackend(fwBackend({ setIn }))
  expect([set.file, set.check.text]).toEqual([file, command])
})
