import { expect, test } from "vitest"
import { awaitsTable, backendLine, callOff, forwardingCommand, forwardingDone, forwardingOffIn, guideTo, setBackend } from "./docker-backend"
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
  ['Docker does not start: "firewall-backend" is set twice.', undefined, ({ docker, b }) => !docker.available && b.alsoIn !== undefined],
  ["Docker does not start while IPv4 forwarding is off.", undefined, ({ docker, b }) => !docker.available && (b.strategy === "nftables" || b.next === "nftables") && !b.forwarding.ipv4.now],
  [null, undefined, ({ docker }) => !docker.available],
  ["Docker starts with iptables next. Darkpanel then changes its rules by itself.", undefined, ({ b, docker, ufw }) => b.strategy === "nftables" && b.next === "iptables" && docker.enabled && ufw],
  ["Docker starts with iptables next. Published ports are then open to everyone.", undefined, ({ b }) => b.strategy === "nftables" && b.next === "iptables"],
  ["Docker uses nftables. Darkpanel's rules decide who reaches published ports.", undefined, ({ b }) => b.strategy === "nftables" && b.published === "darkpanel"],
  [CLOSED, undefined, ({ b, docker }) => b.strategy === "nftables" && b.published === "closed" && docker.enabled],
  ["Docker uses nftables. UFW closes published ports and cuts containers off.", undefined, ({ b }) => b.strategy === "nftables" && b.published === "closed"],
  ["Docker uses nftables. UFW closes published ports but for those that its own rules open.", undefined, ({ b }) => b.strategy === "nftables" && b.published === "some"],
  ["Docker uses nftables. Some published ports are open past Darkpanel's rules.", undefined, ({ b }) => b.strategy === "nftables" && b.published === "past"],
  ["Docker uses nftables. Who reaches published ports cannot be told.", undefined, ({ b }) => b.strategy === "nftables" && b.published === "unknown"],
  ["Docker uses nftables. Published ports are open to everyone.", undefined, ({ b }) => b.strategy === "nftables" && b.published === "open"],
  ["Docker starts with nftables next, which this host should not use yet.", undefined, ({ b }) => b.next === "nftables" && b.against !== undefined],
  ["Docker starts with nftables next. Turn on UFW and the integration before that.", undefined, ({ b, docker, ufw }) => b.next === "nftables" && (!docker.enabled || !ufw)],
  ["Docker starts with nftables next. Do not restart the host yet.", "prepare", ({ b }) => b.next === "nftables" && !(b.table === "loaded" && b.tableAtBoot)],
  ["Docker starts with nftables next, and Darkpanel's table is loaded.", undefined, ({ b }) => b.next === "nftables"],
  ["Docker uses iptables, and `/etc/docker/daemon.json` keeps it there.", undefined, ({ b }) => b.pin === "darkpanel" || b.pin === "other"],
  ["Docker uses iptables. Darkpanel cannot keep it there.", undefined, ({ b }) => b.pin === "blocked"],
  ["Nothing keeps Docker on iptables: an update may switch it.", "keep", ({ b, docker }) => b.pin === "unset" && docker.enabled],
  ["Docker uses iptables.", undefined, () => true],
]

const both = [true, false]
const EXTRAS: { now: boolean; alsoIn?: string; against?: string[] }[] = [{ now: true }, { now: false }, { now: true, alsoIn: "/usr/lib/systemd/system/docker.service" }, { now: true, against: ["Docker is too old"] }]
// The table that is loaded, and whether the boot loads it.
const TABLES = [[undefined, undefined], ["loaded", true], ["loaded", undefined], ["missing", undefined], ["different", true]] as const
const HOSTS = (["iptables", "nftables"] as const).flatMap((strategy) =>
  (["iptables", "nftables"] as const).flatMap((next) =>
    (["darkpanel", "other", "unset", "blocked", "none"] as const).flatMap((pin) =>
      TABLES.flatMap(([table, tableAtBoot]) =>
        (strategy === "iptables" ? [undefined] : (["darkpanel", "past", "closed", "some", "open", "unknown"] as const)).flatMap((published) =>
          both.flatMap((enabled) => both.flatMap((ufw) => both.flatMap((available) => EXTRAS.map(({ now, ...extra }): Host => {
            const b = fwBackend({ strategy, next, pin, table, tableAtBoot, published, ...extra, setIn: "/etc/docker/daemon.json", forwarding: { ipv4: { now, atBoot: true } } })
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

test("a line promises nothing of Darkpanel where it leaves the host alone, and nothing of a host that must not move", () => {
  const untrue = HOSTS.filter(({ b, docker, ufw }) => {
    const line = backendLine(docker, ufw)
    const cares = docker.enabled && ufw
    return (
      (/by itself/.test(line?.text ?? "") && !cares) ||
      ((line?.pill !== undefined || line?.button === "prepare") && !(cares && b.against === undefined && docker.available)) ||
      (line?.pill !== undefined && !(b.table === "loaded" && b.tableAtBoot)) ||
      (awaitsTable(docker, ufw) && !(cares && b.next === "nftables" && b.table !== undefined && !(b.table === "loaded" && (b.tableAtBoot || b.strategy === "nftables"))))
    )
  })
  expect(untrue).toEqual([])
})

test("a host that should not move says why and how to call it off", () => {
  expect(backendLine(dockerStates.nextAgainst, true)).toMatchObject({
    reasons: dockerStates.nextAgainst.backend!.against,
    help: 'To stay on iptables, take "firewall-backend" out of `/etc/docker/daemon.json` again. Docker need not restart.',
  })
  expect(callOff(fwBackend({ setIn: "/a", alsoIn: "/b" }))).toContain("out of `/a` and `/b` again")
})

test("the card is read often only while Darkpanel's table is about to come", () => {
  const { nextNftables, prepared, nftablesClosed } = dockerStates
  const without = (docker: DockerStatus): DockerStatus => ({ ...docker, backend: { ...docker.backend!, table: undefined } })
  expect([awaitsTable(nextNftables, true), awaitsTable(nftablesClosed, true)]).toEqual([true, true])
  expect([awaitsTable(nextNftables, false), awaitsTable(prepared, true), awaitsTable({ ...nextNftables, enabled: false }, true)]).toEqual([false, false, false])
  expect(awaitsTable(without(nextNftables), true), "no program nft, so no table is wanted").toBe(false)
  expect(awaitsTable(dockerStates.nextNotAtBoot, true), "the boot does not load the table yet").toBe(true)
  expect(awaitsTable(undefined, true)).toBe(false)
})

test("the guide leads to the other backend, and back from nftables while Docker does not answer", () => {
  const { pinned, nftables, notForwarding, prepared, missing, oldAgent } = dockerStates
  expect([pinned, nftables, notForwarding, { ...prepared, available: false }, missing, oldAgent].map(guideTo)).toEqual(["nftables", "iptables", "iptables", "iptables", null, null])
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

test("what a later file turns off at boot is changed there, and not written once more", () => {
  const on = { now: true, atBoot: true }
  const off = { atBoot: false, offIn: "/etc/sysctl.d/99-sysctl.conf" }
  const now = { ipv4: { now: true, ...off }, ipv6: { now: true, ...off } }
  expect([forwardingCommand(now), forwardingDone(now), forwardingOffIn(now)]).toEqual([null, false, ["/etc/sysctl.d/99-sysctl.conf"]])
  const later = { ipv4: { now: false, ...off }, ipv6: on }
  expect(forwardingCommand(later)?.text, "it still turns forwarding on now").toContain("printf '%s\\n' 'net.ipv4.ip_forward = 1' |")
  expect([forwardingDone({ ipv4: on, ipv6: on }), forwardingOffIn({ ipv4: on })]).toEqual([true, []])
})

test("Docker's own file is the one to change while nothing names a backend", () => {
  const { file, check } = setBackend(dockerStates.otherFile.backend!)
  expect([file, check.text]).toEqual(["/etc/docker/other.json", "sudo dockerd --validate --config-file=/etc/docker/other.json"])
  const none = setBackend(fwBackend({ configFile: undefined }))
  expect([none.file, none.check.text]).toEqual([null, "sudo systemctl daemon-reload"])
})

test.each([
  [undefined, "/etc/docker/daemon.json", "sudo dockerd --validate --config-file=/etc/docker/daemon.json"],
  ["/etc/docker/other.json", "/etc/docker/other.json", "sudo dockerd --validate --config-file=/etc/docker/other.json"],
  ["/usr/lib/systemd/system/docker.service", "/usr/lib/systemd/system/docker.service", "sudo systemctl daemon-reload"],
])("a backend named in %s is set in that file", (setIn, file, command) => {
  const set = setBackend(fwBackend({ setIn }))
  expect([set.file, set.check.text]).toEqual([file, command])
})
