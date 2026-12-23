import type { BackendName, DockerBackend, DockerStatus, Forwarding } from "./types"

const DAEMON_FILE = "/etc/docker/daemon.json"
const SYSCTL_FILE = "/etc/sysctl.d/60-docker-forwarding.conf"

export const RESTART_DOCKER = "sudo systemctl restart docker"

export interface Command {
  label: string
  text: string
}

// BackendLine is what the card says of Docker's backend, a file name in it between
// backquotes, and what helps beside it.
export interface BackendLine {
  text: string
  pill?: string
  tip?: { label: string; text: string }
  reasons?: string[] // of a line that warns, and what to do about it
  help?: string
  command?: Command
  button?: "update" | "prepare" | "keep"
}

// backendLine is the first line that fits, null where there is nothing to say.
export function backendLine({ available, enabled, backend }: DockerStatus, ufwOn: boolean): BackendLine | null {
  if (backend === undefined) return { text: "Update the agent to see which firewall backend Docker uses.", button: "update" }
  const { strategy, next, setIn, alsoIn, pin, published, forwarding } = backend
  if (!available) {
    if (alsoIn !== undefined) {
      return {
        text: 'Docker does not start: "firewall-backend" is set twice.',
        tip: { label: "Where it is set twice", text: `Take it out of ${setIn ?? DAEMON_FILE} or out of ${alsoIn}.` },
      }
    }
    if ((strategy !== "nftables" && next !== "nftables") || forwarding.ipv4.now) return null
    return {
      text: "Docker does not start while IPv4 forwarding is off.",
      tip: { label: "About Docker's networks", text: "Networks that stay without connections must be removed and created again." },
      command: { label: "Turn IPv4 forwarding on", text: "sudo sysctl -w net.ipv4.ip_forward=1" },
    }
  }
  if (strategy === "nftables") {
    if (next === "iptables") {
      if (enabled && ufwOn) return { text: "Docker starts with iptables next. Darkpanel then changes its rules by itself." }
      return {
        text: "Docker starts with iptables next. Published ports are then open to everyone.",
        tip: { label: "How to keep them closed", text: "Turn on UFW and the integration before Docker starts." },
      }
    }
    if (published === "darkpanel") return { text: "Docker uses nftables. Darkpanel's rules decide who reaches published ports." }
    if (published === "past") return { text: "Docker uses nftables. Some published ports are open past Darkpanel's rules." }
    if (published === "unknown") return { text: "Docker uses nftables. Who reaches published ports cannot be told." }
    if (published === "open") return { text: "Docker uses nftables. Published ports are open to everyone." }
    if (published === "some") return { text: "Docker uses nftables. UFW closes published ports but for those that its own rules open." }
    return {
      text: enabled ? "Docker uses nftables. Published ports are closed, containers have no connections." : "Docker uses nftables. UFW closes published ports and cuts containers off.",
    }
  }
  if (next === "nftables") {
    if (backend.against !== undefined) {
      return { text: "Docker starts with nftables next, which this host should not use yet.", reasons: backend.against, help: callOff(backend) }
    }
    if (!enabled || !ufwOn) return { text: "Docker starts with nftables next. Turn on UFW and the integration before that." }
    if (!isPrepared(backend)) return { text: "Docker starts with nftables next. Do not restart the host yet.", button: "prepare" }
    return { pill: "Prepared for nftables", text: "Docker starts with nftables next, and Darkpanel's table is loaded." }
  }
  if (pin === "darkpanel" || pin === "other") return { text: `Docker uses iptables, and \`${setIn ?? DAEMON_FILE}\` keeps it there.` }
  if (pin === "blocked") {
    return {
      text: "Docker uses iptables. Darkpanel cannot keep it there.",
      tip: { label: "Why Darkpanel cannot keep it there", text: `Docker's backend cannot be kept in ${DAEMON_FILE}: ${backend.pinBlocked}` },
    }
  }
  if (pin === "unset" && enabled) {
    const forwards = forwarding.ipv4.atBoot && forwarding.ipv6?.atBoot !== false
    return {
      text: "Nothing keeps Docker on iptables: an update may switch it.",
      tip: forwards ? undefined : { label: "What a switch does", text: "Containers lose connections, and Docker may not start after a reboot." },
      button: "keep",
    }
  }
  return { text: "Docker uses iptables." }
}

// isPrepared tells whether a host may be restarted into nftables: Darkpanel's table is
// loaded, and the next start loads it, too.
export const isPrepared = ({ table, tableAtBoot }: DockerBackend) => table === "loaded" && tableAtBoot === true

// awaitsTable tells whether Darkpanel is about to load its table, now or for the boot that
// brings nftables. It never does with the integration or UFW off, and the table is absent
// where none is wanted.
export function awaitsTable(docker: DockerStatus | undefined, ufwOn: boolean) {
  const backend = docker?.backend
  if (docker?.enabled !== true || !ufwOn || backend?.next !== "nftables" || backend.table === undefined) return false
  return backend.strategy === "nftables" ? backend.table !== "loaded" : !isPrepared(backend)
}

const forwards = (family: Forwarding | undefined) => family === undefined || (family.now && family.atBoot)

export const forwardingDone = ({ ipv4, ipv6, acceptRa = [] }: DockerBackend["forwarding"]) => forwards(ipv4) && forwards(ipv6) && acceptRa.length === 0

// forwardingOffIn are the files to change by hand, because they come after the one of
// forwardingCommand at boot.
export const forwardingOffIn = ({ ipv4, ipv6 }: DockerBackend["forwarding"]): string[] => [...new Set([ipv4.offIn, ipv6?.offIn].filter((file) => file !== undefined))]

const lacks = (family: Forwarding | undefined) => !forwards(family) && !(family?.now === true && family.offIn !== undefined)

// forwardingCommand turns on what this host lacks of what Docker needs on nftables, now and
// at boot; null for nothing that it could turn on. It adds to the file, which can hold lines of an earlier run. A
// route learned from a router goes when forwarding comes, so the line that keeps it is first.
export function forwardingCommand({ ipv4, ipv6, acceptRa = [] }: DockerBackend["forwarding"]): Command | null {
  const lines = [
    ...acceptRa.map((name) => (name.includes(".") ? `net/ipv6/conf/${name}/accept_ra = 2` : `net.ipv6.conf.${name}.accept_ra = 2`)),
    ...(lacks(ipv4) ? ["net.ipv4.ip_forward = 1"] : []),
    ...(lacks(ipv6) ? ["net.ipv6.conf.default.forwarding = 1", "net.ipv6.conf.all.forwarding = 1"] : []),
  ]
  if (lines.length === 0) return null
  return { label: "Turn forwarding on", text: `printf '%s\\n' ${lines.map((line) => `'${line}'`).join(" ")} | sudo tee -a ${SYSCTL_FILE} && sudo sysctl -p ${SYSCTL_FILE}` }
}

// setBackend is where the next start of Docker takes its backend from, and the command
// that has Docker check the file, or systemd read a unit file or drop-in again. The file is
// null while nothing names a backend and Docker is told to read none.
export function setBackend({ setIn, configFile }: DockerBackend): { file: string | null; check: Command } {
  const file = setIn ?? configFile ?? null
  if (file === null) return { file, check: { label: "Have systemd read it", text: "sudo systemctl daemon-reload" } }
  if (file.includes("/systemd/")) return { file, check: { label: "Have systemd read it", text: "sudo systemctl daemon-reload" } }
  return { file, check: { label: "Check the file", text: `sudo dockerd --validate --config-file=${file}` } }
}

// TOO_OLD is the reason against nftables that an update of Docker takes away.
export const TOO_OLD = /^Docker \S+ or later is needed/

// callOff is how a host whose Docker still uses iptables stays there, although its next
// start is to use nftables. An old Docker does not know the setting with any value.
export const callOff = ({ setIn, alsoIn }: DockerBackend) =>
  `To stay on iptables, take "firewall-backend" out of \`${setIn ?? DAEMON_FILE}\`${alsoIn === undefined ? "" : ` and \`${alsoIn}\``} again. Docker need not restart.`

// guideTo is the backend that the guide leads to: the other one, or away from nftables
// when Docker does not answer. It is null while there is nothing to lead away from.
export function guideTo({ available, backend }: DockerStatus): BackendName | null {
  if (backend === undefined) return null
  if (available) return backend.strategy === "nftables" ? "iptables" : "nftables"
  return backend.strategy === "nftables" || backend.next === "nftables" ? "iptables" : null
}
