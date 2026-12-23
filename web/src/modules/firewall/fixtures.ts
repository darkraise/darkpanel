import type { DockerBackend, DockerBinding, DockerNetwork, DockerStatus, ExposureView, FirewallStatus, Rule, SnapshotInfo } from "./types"

// Test fixtures of the firewall pages: a status, rules and snapshots with
// the fields each test overrides.

export function fwRule(over: Partial<Rule> = {}): Rule {
  return { id: "01JD0000000000000000000001", action: "allow", direction: "in", proto: "tcp", from: "any", to: "any", toPort: "443", family: "both", origin: "darkpanel", comment: "web", ...over }
}

export function fwStatus(over: Partial<FirewallStatus> = {}): FirewallStatus {
  return {
    configured: { enabled: true, logLevel: "low", ipv6: true, defaults: { incoming: "DROP", outgoing: "ACCEPT", routed: "DROP" } },
    loaded: {
      variant: "nft",
      ipv6: true,
      sysctl: { "net/ipv4/ip_forward": "0", "net/ipv4/conf/all/rp_filter": "2" },
      chains: [
        { family: "v4", table: "filter", chain: "INPUT", policy: "DROP", rules: 3 },
        { family: "v4", table: "filter", chain: "ufw-user-input", rules: 2 },
      ],
    },
    rules: [
      fwRule(),
      fwRule({ id: "manual-0123456789abcdef", toPort: "22", origin: "manual", comment: "" }),
      fwRule({ id: "manual-fedcba9876543210", proto: "any", toPort: undefined, origin: "manual", comment: "", raw: "allow any 22 0.0.0.0/0 any 0.0.0.0/0 in_eth0 -m owner" }),
    ],
    active: true,
    inSync: true,
    outOfSync: [],
    supported: true,
    unsupported: [],
    ...over,
  }
}

export function fwSnapshot(over: Partial<SnapshotInfo> = {}): SnapshotInfo {
  return { id: "01JD00000000000000000000S1", createdAt: "2026-10-24T08:00:00Z", changeId: "c1", actor: "user:u1", system: false, pinned: false, baseline: false, enabled: true, ...over }
}

export function fwBinding(over: Partial<DockerBinding> = {}): DockerBinding {
  return { binding: { selector: "web", hostPort: 8080, proto: "tcp" }, id: "a1b2c3d4e5f6", containers: ["web"], containerPort: 80, allowed: ["any"], denied: [], ...over }
}

const DAEMON_FILE = "/etc/docker/daemon.json"
const FORWARDS = { now: true, atBoot: true }

export function fwBackend(over: Partial<DockerBackend> = {}): DockerBackend {
  return { strategy: "iptables", next: "iptables", configFile: DAEMON_FILE, pin: "unset", whenOff: "open", forwarding: { ipv4: FORWARDS }, ...over }
}

export function fwDocker(over: Partial<DockerStatus> = {}): DockerStatus {
  return {
    available: true,
    version: "29.9.1",
    driver: "iptables",
    dockerVariant: "nft",
    ufwVariant: "nft",
    rawProtection: true,
    supported: true,
    enabled: true,
    health: "ok",
    networks: [{ name: "bridge", id: "0123456789abcdef", bridge: "docker0", subnets: ["172.17.0.0/16"], protected: true }],
    settings: { privateSources: ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7", "fe80::/10"], forwardExemptions: [] },
    rules: [{ id: "01JD000000000000000000R001", binding: { selector: "web", hostPort: 8080, proto: "tcp" }, kind: "allow" }],
    bindings: [fwBinding()],
    backend: fwBackend(),
    ...over,
  }
}

const DROP_IN = "/etc/systemd/system/docker.service.d/override.conf"

// onIptables is a host whose Docker could use either backend, and onNftables one that has
// moved, with Darkpanel's table in place.
const onIptables = (backend: Partial<DockerBackend>, over: Partial<DockerStatus> = {}) => fwDocker({ version: "29.10.2", ...over, backend: fwBackend(backend) })

function onNftables(backend: Partial<DockerBackend>, over: Partial<DockerStatus> = {}): DockerStatus {
  const moved: Partial<DockerBackend> = { strategy: "nftables", next: "nftables", setIn: DAEMON_FILE, pin: "none", table: "loaded", tableAtBoot: true, published: "darkpanel", whenOff: "closed" }
  return onIptables({ ...moved, ...backend }, { driver: "nftables", dockerVariant: undefined, ...over })
}

const UNREACHABLE = "the Docker daemon is not reachable"
const noAnswer: Partial<DockerStatus> = {
  available: false, reason: UNREACHABLE, version: undefined, driver: undefined, dockerVariant: undefined, ufwVariant: undefined, rawProtection: false, supported: false, health: "unsupported", networks: [], bindings: [],
}

const unguarded = (reason: string): DockerNetwork[] => [{ name: "bridge", id: "0123456789abcdef", bridge: "docker0", subnets: ["172.17.0.0/16"], protected: false, reason }]
const isOff: Partial<DockerStatus> = { enabled: false, health: "off", networks: unguarded("the Docker integration is off") }

const FORWARDING =
  "printf '%s\\n' 'net.ipv6.conf.eth0.accept_ra = 2' 'net/ipv6/conf/eth0.100/accept_ra = 2' 'net.ipv4.ip_forward = 1' 'net.ipv6.conf.default.forwarding = 1' 'net.ipv6.conf.all.forwarding = 1' | sudo tee -a /etc/sysctl.d/60-docker-forwarding.conf && sudo sysctl -p /etc/sysctl.d/60-docker-forwarding.conf"
const LEARNED_ROUTE = "The kernel then drops the route it learned from the router."

const TOO_OLD = "Docker 29.10.0 or later is needed, and this host has 28.5.1"
const FOREIGN_TABLE = "Another program's nftables table is loaded (inet mine). Darkpanel would close every published port, and containers would have no connections."

// long is a name or rule that takes n characters, without a place to break.
const long = (text: string, n: number) => text.padEnd(n, "x")

const worst = onNftables(
  {
    table: "different", tableAtBoot: undefined, published: "unknown",
    openPorts: Array.from({ length: 12 }, (_, i) => `port ${20_000 + i}/tcp of ${long(`tenant-${i}-web-`, 64)} over IPv6`),
    unsurePorts: Array.from({ length: 12 }, (_, i) => `port [2001:db8:85a3:8d3:1319:8a2e:370:${i}]:${30_000 + i}/tcp of ${long(`tenant-${i}-web-`, 64)}`),
  },
  {
    health: "broken",
    rawProtection: false,
    issues: Array.from({ length: 40 }, (_, i) => ({
      level: i % 3 === 0 ? "broken" : "degraded",
      reason: `${i + 1}: ${long("br-", 15)} loses its IPv6 route when forwarding is turned on.`,
      ...(i % 2 === 0 && { detail: LEARNED_ROUTE }),
      ...(i % 5 === 0 && { command: `printf '%s\\n' 'net.ipv6.conf.${long("eth", 15)}.accept_ra = 2' 'net.ipv4.ip_forward = 1' | sudo tee -a /etc/sysctl.d/60-docker-forwarding.conf` }),
      repairable: i % 2 === 1,
    })),
    foreignRules: Array.from({ length: 12 }, (_, i) => `v4 -A DOCKER-USER -s 203.0.113.${i}/32 -m comment --comment ${long("placed-by-hand-", 120)} -j DROP`),
    manualAllowances: Array.from({ length: 12 }, (_, i) => `allow route proto tcp from 2001:db8:85a3:8d3:1319:8a2e:${i}:0/112 to 2001:db8:2::${i} port ${9000 + i}`),
    manualDenials: Array.from({ length: 12 }, (_, i) => `deny route proto tcp from 2001:db8:85a3:8d3:1319:8a2e:${i}:0/112 to 2001:db8:1::${i} port ${8000 + i}`),
    networks: Array.from({ length: 64 }, (_, i) => ({
      name: long(`tenant-${i}-`, 64), id: `net-${i}`, bridge: `br-${String(i).padStart(12, "0")}`, subnets: [`10.${i}.0.0/16`, `fd00:${i}:85a3:8d3:1319:8a2e:370:0/112`],
      protected: i % 4 !== 0, reason: i % 4 === 0 ? "custom bridge name with a non-private subnet" : undefined,
    })),
    settings: {
      privateSources: Array.from({ length: 32 }, (_, i) => `fd00:${i}:85a3:8d3:1319:8a2e:370:0/112`),
      forwardExemptions: Array.from({ length: 6 }, (_, i) => ({ inInterface: long("eth", 15), origDestination: `203.0.113.${i}`, origPort: 60_000 + i, destination: `192.168.100.${i}`, proto: "tcp" as const, port: 50_000 + i })),
    },
    bindings: Array.from({ length: 200 }, (_, i) => fwBinding({ id: `binding-${i}`, binding: { selector: long(`tenant-${i}/web-`, 64), hostPort: 20_000 + i, proto: "tcp" } })),
  },
)

// dockerStates are the hosts that the Docker integration can meet, one for each line on the
// backend and for each finding that looks different.
export const dockerStates = {
  pinned: onIptables({ pin: "darkpanel", setIn: DAEMON_FILE }),
  pinnedByOther: onIptables({ pin: "other", setIn: DROP_IN }),
  pinBlocked: onIptables({ pin: "blocked", pinBlocked: "it starts with a byte order mark" }),
  unpinned: onIptables({ forwarding: { ipv4: { now: true, atBoot: false } } }),
  off: onIptables({}, isOff),
  oldDocker: onIptables({ pin: "none", against: [TOO_OLD] }, { version: "28.5.1" }),
  foreignTable: onIptables({ against: [FOREIGN_TABLE] }),
  twice: onIptables(
    { setIn: DAEMON_FILE, alsoIn: DROP_IN, pin: "other" },
    { health: "degraded", issues: [{ level: "degraded", reason: 'Docker does not start again: "firewall-backend" is set twice.', detail: `In ${DAEMON_FILE} and in ${DROP_IN}.` }] },
  ),
  otherFile: onIptables({ configFile: "/etc/docker/other.json", pin: "blocked", pinBlocked: "Docker reads /etc/docker/other.json instead" }),
  nextAgainst: onIptables({ next: "nftables", setIn: DAEMON_FILE, pin: "none", table: "loaded", against: [TOO_OLD, FOREIGN_TABLE] }, { version: "28.5.1" }),
  nextNftablesOff: onIptables({ next: "nftables", setIn: DAEMON_FILE, pin: "none" }, isOff),
  nextNftables: onIptables(
    { next: "nftables", setIn: DAEMON_FILE, pin: "none", table: "missing", forwarding: { ipv4: { now: true, atBoot: false }, ipv6: { now: false, atBoot: false }, acceptRa: ["eth0", "eth0.100"] } },
    {
      health: "broken",
      issues: [
        { level: "degraded", reason: "Docker starts with nftables next, and Darkpanel's table is not loaded.", detail: "Do not restart the host yet.", repairable: true },
        { level: "broken", reason: "IPv6 forwarding is off.", detail: "Containers have no IPv6 connections, and Docker loses its networks with IPv6 at its next start.", command: FORWARDING },
        { level: "degraded", reason: "IPv4 forwarding is not turned on at boot.", detail: "After the next start Docker does not start.", command: FORWARDING },
        { level: "degraded", reason: "IPv6 forwarding is not turned on at boot.", detail: "After the next start Docker loses its networks with IPv6.", command: FORWARDING },
        { level: "degraded", reason: "eth0 loses its IPv6 route when forwarding is turned on.", detail: LEARNED_ROUTE, command: FORWARDING },
        { level: "degraded", reason: "eth0.100 loses its IPv6 route when forwarding is turned on.", detail: LEARNED_ROUTE, command: FORWARDING },
        { level: "degraded", reason: "nftables.service is running.", detail: "Stopping or restarting it clears every firewall rule of this host.", command: "sudo systemctl disable nftables" },
      ],
    },
  ),
  nextNotAtBoot: onIptables(
    { next: "nftables", setIn: DAEMON_FILE, pin: "none", table: "loaded" },
    {
      health: "degraded",
      issues: [{ level: "degraded", reason: "Darkpanel's table is not loaded at boot: its unit is missing or off.", detail: "Do not restart the host yet.", repairable: true }],
    },
  ),
  offAtBoot: onIptables(
    { next: "nftables", setIn: DAEMON_FILE, pin: "none", table: "loaded", tableAtBoot: true, forwarding: { ipv4: { now: true, atBoot: false, offIn: "/etc/sysctl.d/99-sysctl.conf" } } },
    {
      health: "degraded",
      issues: [
        {
          level: "degraded", reason: "IPv4 forwarding is not turned on at boot.",
          detail: "After the next start Docker does not start. /etc/sysctl.d/99-sysctl.conf turns it off: change it there.",
        },
      ],
    },
  ),
  prepared: onIptables({ next: "nftables", setIn: DAEMON_FILE, pin: "none", table: "loaded", tableAtBoot: true }),
  nftables: onNftables({}),
  nftablesClosed: onNftables(
    { table: "missing", tableAtBoot: undefined, published: "closed" },
    {
      health: "broken",
      issues: [
        { level: "broken", reason: "Darkpanel's table for Docker is not loaded.", detail: "Published ports are closed, and containers have no connections.", repairable: true },
        { level: "broken", reason: "Docker's nftables rules are incomplete.", detail: "Missing: ip docker-bridges filter-FORWARD.", command: "sudo systemctl restart docker" },
      ],
      networks: unguarded("Darkpanel's table for Docker is not loaded"),
    },
  ),
  nftablesOff: onNftables({ table: undefined, tableAtBoot: undefined, published: "closed" }, isOff),
  nftablesSome: onNftables(
    { table: undefined, tableAtBoot: undefined, published: "some", whenOff: "some", openPorts: ["port 8080/tcp of web"] },
    { ...isOff, manualAllowances: ["allow route in on eth0 out on docker0 (manual)"] },
  ),
  nftablesPast: onNftables(
    { published: "past", openPorts: ["port 9090/tcp of app over IPv6"] },
    {
      health: "degraded",
      issues: [
        {
          level: "degraded", reason: "UFW is off.",
          detail: "Darkpanel's table still filters published ports, but for those that docker-proxy serves: they are open to everyone.",
        },
      ],
      networks: unguarded("UFW is off"),
    },
  ),
  nftablesUnknown: onNftables(
    { published: "unknown", whenOff: "unknown", openPorts: ["port 9090/tcp of app over IPv6"], unsurePorts: ["port 8443/tcp of web", "port 203.0.113.1:8082/tcp of web"] },
    { networks: unguarded("whether port 8443/tcp of web is closed cannot be told") },
  ),
  nftablesOpen: onNftables({ table: undefined, tableAtBoot: undefined, published: "open", whenOff: "open" }, isOff),
  nftablesBlocked: onNftables(
    { published: "closed" },
    {
      health: "broken",
      issues: [{ level: "broken", reason: "UFW lacks the rule for traffic that Darkpanel's table allows (IPv4).", detail: "Containers have no connections." }],
      repairBlocked: ["nftables table inet mine has a base chain with rules"],
    },
  ),
  nextIptables: onNftables({ next: "iptables" }),
  nextIptablesOff: onNftables({ next: "iptables", table: undefined, tableAtBoot: undefined, published: "closed" }, isOff),
  unsupported: onNftables(
    { published: "closed" },
    {
      version: "29.4.1", supported: false, health: "unsupported",
      unsupported: ['Docker 29.4.1 uses its nftables backend, which Darkpanel supports from Docker 29.10.0: update Docker, or set "firewall-backend" to "iptables" in /etc/docker/daemon.json and restart Docker'],
    },
  ),
  denied: onNftables(
    {},
    {
      health: "degraded",
      issues: [{ level: "degraded", reason: "DOCKER-USER holds rules that stop working at the next start.", detail: "v4 -A DOCKER-USER -s 192.0.2.0/24 -j DROP" }],
      foreignRules: ["v4 -A DOCKER-USER -s 192.0.2.0/24 -j DROP"],
      manualRoutes: ["allow route proto tcp from any to 172.17.0.2 port 80"],
      manualDenials: ["deny route proto tcp from any to 172.17.0.3 port 443"],
    },
  ),
  notForwarding: onNftables({ forwarding: { ipv4: { now: false, atBoot: false } } }, noAnswer),
  notStarting: onNftables({ alsoIn: DROP_IN }, noAnswer),
  missing: onIptables({ pin: "blocked", pinBlocked: UNREACHABLE }, { ...noAnswer, enabled: false }),
  oldAgent: fwDocker({ backend: undefined }),
  worst,
} satisfies Record<string, DockerStatus>

export type DockerState = keyof typeof dockerStates

export function fwExposure(over: Partial<ExposureView> = {}): ExposureView {
  return {
    rows: [
      {
        proto: "tcp",
        addr: "0.0.0.0",
        port: 22,
        family: "v4",
        process: "sshd",
        classes: [
          { class: "internet", verdict: "open", decidedBy: "filter/ufw-user-input#1" },
          { class: "private", range: "10.0.0.0/8", verdict: "open", decidedBy: "filter/ufw-user-input#1" },
        ],
      },
      {
        proto: "tcp",
        addr: "0.0.0.0",
        port: 8080,
        family: "v4",
        container: { name: "web", binding: { selector: "web", hostPort: 8080, proto: "tcp" }, containerPort: 80, proxied: false },
        classes: [{ class: "internet", verdict: "partial", allowed: [{ sources: ["198.51.100.0/24"], decidedBy: "filter/darkpanel-docker-deny#1" }] }],
      },
    ],
    ...over,
  }
}
