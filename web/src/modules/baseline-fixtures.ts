// The security check's fixture data: what its reads answer, in their API shapes,
// for the state boards, the unit tests and the e2e mock API. A test holds every
// answer to its schema and to what the rules of the controller can say. The worst
// cases hold what the pages must hold: 300 findings with titles of 90 characters,
// a path of 255, a value of 300, a reason of 500 and a command of 300, and 200
// hosts with names of 64 characters.

import type { Plan } from "@/api/types"
import type { Acceptance, Attempt, Check, Counts, Finding, Remedy, Report, Row, Severity } from "./baseline/types"

const NOW = "2026-12-22T13:22:00Z"
const HOUR = 60
const DAY = 24 * HOUR
const at = (minutesAgo: number) => new Date(Date.parse(NOW) - minutesAgo * 60_000).toISOString().replace(".000", "")
const LONG = (prefix: string, length: number) => (prefix + "-segment".repeat(Math.ceil(length / 8))).slice(0, length)

export const baselineNow = NOW

type CheckText = [id: string, title: string, expected: string, why: string, read: string]

const TEXTS = {
  SSH: [
    ["ssh.root-password", "Root sign-in with a password", "Root uses a key or does not sign in", "Everybody knows this account's name. One right guess gives full control of the host.", "permitrootlogin without-password; root password locked"],
    ["ssh.password", "Password sign-in over SSH", "Keys only, or SSH open to chosen addresses only", "Programs try passwords on every public SSH port all day. One weak or reused password is enough.", "passwordauthentication no; kbdinteractiveauthentication no"],
    ["ssh.guessing", "Brake on password guessing", "fail2ban, CrowdSec or sshd's own penalties", "A program can try thousands of passwords an hour.", "jail sshd running"],
    ["ssh.weak-algorithms", "Old SSH encryption", "No algorithm that OpenSSH has turned off", "OpenSSH turned these algorithms off because they are known to be weak. A setting on this host turns them on again.", "kexalgorithms sntrup761x25519-sha512; ciphers chacha20-poly1305; macs umac-128-etm"],
    ["ssh.weak-keys", "Weak SSH keys", "Ed25519, ECDSA, or RSA from 2,048 bits", "A key this short can be computed, and then it opens the host.", "ssh_host_rsa_key 3072 bits; keys of deploy 4096 bits"],
    ["ssh.risky-options", "Risky SSH options", "sshd's own defaults", "This option weakens a check that sshd makes by default.", "permitemptypasswords no; strictmodes yes; usepam yes; permittunnel no"],
  ],
  Accounts: [
    ["accounts.empty-password", "Accounts without a password", "A password or a lock", "Whoever reaches the console, or is on the host as another user, becomes this account without typing anything.", "accounts with a login shell: root, anna, deploy"],
    ["accounts.uid0", "Second root accounts", "Only root has user id 0", "This account is root under another name. Intruders add one to come back.", "user id 0: root"],
    ["accounts.weak-hash", "Old password storage", "yescrypt, bcrypt or SHA-512", "If the password file ever leaks, passwords stored this way are found within minutes.", "anna yescrypt; deploy yescrypt"],
    ["sudo.passwordless", "Root without a password", "Such rights only for people who sign in with a key", "Whoever takes over this account is root at once.", "rules for every command: group sudo, with a password"],
  ],
  Updates: [
    ["os.ended", "End of support", "A release that gets security updates", "After this day new holes stay open while everybody can read about them.", "Debian 12; last day 2028-06-30"],
    ["updates.security", "Security updates", "Installed within 2 days", "The holes these updates close are public. Attacks often begin within days.", "none waits; security archive of 2026-12-22"],
    ["updates.automatic", "Automatic security updates", "On, with a good run at every interval", "Without them a fix waits until somebody thinks of it.", "unattended-upgrades on; last good run 2026-12-22"],
    ["updates.reboot", "Restart due", "A restart after a new kernel or library", "The repaired version is installed, but the old one still runs.", "no restart required"],
    ["apt.unsigned", "Unsigned package sources", "Every source is signed", "apt installs whatever such a source sends, also when somebody on the way changed it.", "4 sources, all signed"],
    ["apt.stale", "Package lists", "Refreshed within 3 days, security archive included", "Without fresh lists nobody can see which updates wait. apt ends without an error when a source fails, so its own stamps prove nothing.", "refreshed 2026-12-22; security archive of 2026-12-22"],
    ["packages.unsupported", "Packages without support", "Packages that still get fixes", "Holes found in it from now on stay open in this release.", "none of 9 packages without support"],
    ["packages.vendor-behind", "Updates of other vendors", "Installed within 30 days", "These vendors do not mark security fixes, so an old version may hide one.", "Docker CE current"],
  ],
  "Firewall and ports": [
    ["firewall.off", "Firewall", "Incoming connections are refused unless a rule allows them", "Every service that listens is open to everybody, also one that somebody installs tomorrow.", "ufw on; incoming refused; forwarded refused"],
    ["ports.no-login-service", "Services that often have no login", "Bound to 127.0.0.1 or a private network", "Programs search the internet for this port and steal or delete what they find. It often runs without a login.", "none of 8 ports is open"],
    ["ports.internal-service", "Internal services open to everybody", "Open to the hosts that need it", "Such services are made for private networks. Passwords are guessed and holes are tried here first.", "5432/tcp bound to 10.0.0.5"],
    ["ports.unplanned", "Open ports without a rule", "Each open port has a rule", "Docker can open published ports past the firewall, so this port may be open by accident.", "open by a rule: 22/tcp, 80/tcp, 443/tcp"],
  ],
  Docker: [
    ["docker.api-tcp", "Docker's API on the network", "The local socket only, or client certificates", "Whoever reaches this address controls the host without a password.", "no address outside this host"],
    ["docker.socket-mount", "Containers with Docker's socket", "No container can reach the socket", "A program that controls Docker is root on the host. Mounting it read-only does not help.", "7 containers, none with the socket"],
    ["docker.privileged", "Containers with the host's rights", "Only the capability or device it needs", "Getting out of such a container is easy, so a hole in its program is a hole in the host.", "7 containers, none privileged"],
  ],
  "Files and services": [
    ["files.root-runs-writable", "Files that root runs", "Owner root, writable for root alone", "Whoever may change this file decides what root does next.", "272 paths, all owned by root"],
    ["files.secret-modes", "Password and key files", "Root alone, and the group shadow for the password files", "With the password hashes or the host's key an ordinary user can become root or pose as this host.", "/etc/shadow 0640 root shadow; /etc/sudoers 0440 root root; ssh_host_ed25519_key 0600 root root"],
    ["files.setuid-unowned", "Programs that start as root", "Only programs that packages brought", "Everybody who starts this file acts as root. Intruders leave one behind as a way back.", "12 files, all of packages; searched /usr, /etc, /opt, /srv, /tmp, /var/tmp and /dev/shm, and three levels of /home and /root"],
    ["services.legacy", "Old unencrypted services", "None of them", "Telnet, rsh and their kind send passwords readable through the network.", "none of 20 packages"],
    ["apparmor.off", "AppArmor", "On, with profiles", "It limits what a hijacked service or container may do. Here it limits nothing.", "on; 38 profiles"],
    ["time.unsynced", "Clock", "Set by chrony or systemd-timesyncd", "A wrong clock breaks certificates, one-time codes and the order of log entries.", "the kernel's clock is set"],
  ],
  Kernel: [
    ["net.forwarding", "Forwarding without rules", "Off, or refused by default", "A neighbour can send traffic through this host to the machines behind it.", "net.ipv4.ip_forward 1; forwarded refused"],
    ["kernel.aslr", "Random memory layout", "2", "Attacks on programs work more often when memory always looks the same.", "kernel.randomize_va_space 2"],
    ["kernel.bpf", "Kernel programs of ordinary users", "1 or 2", "It is a common way to become root.", "kernel.unprivileged_bpf_disabled 2"],
    ["kernel.links", "Traps in shared folders", "1 or 2", "Users can place links or files in /tmp that trick programs of root.", "fs.protected_symlinks 1; fs.protected_hardlinks 1; fs.protected_fifos 1; fs.protected_regular 2"],
    ["kernel.suid-dumps", "Memory dumps of root's programs", "0 or 2", "When a program with root's rights crashes, its memory, passwords included, lands in a file others may read.", "fs.suid_dumpable 0"],
    ["net.redirects", "Route changes from neighbours", "Off", "A neighbour in the same network can send this host's traffic another way.", "net.ipv4.conf.eth0.accept_redirects 0"],
    ["net.rp-filter", "Check of sender addresses", "1 or 2", "Packets with a forged sender address are accepted.", "net.ipv4.conf.all.rp_filter 2; net.ipv4.conf.eth0.rp_filter 0"],
    ["net.syncookies", "Floods of half-open connections", "1", "Such a flood can make services unreachable.", "net.ipv4.tcp_syncookies 1"],
    ["kernel.log", "Kernel messages for everybody", "1", "They hold addresses that help an attack.", "kernel.dmesg_restrict 1"],
    ["kernel.ptrace", "Reading other programs' memory", "1 or more", "A hijacked program can read passwords out of the same user's other programs.", "kernel.yama.ptrace_scope 1"],
    ["kernel.pointers", "Kernel addresses", "1 or 2", "Knowing where the kernel's functions lie helps an attack.", "kernel.kptr_restrict 0, with hashed addresses"],
    ["kernel.userns", "User namespaces", "1", "Many holes of the kernel are reached through them.", "kernel.apparmor_restrict_unprivileged_userns 1"],
  ],
} as const satisfies Record<string, CheckText[]>

type CheckId = (typeof TEXTS)[keyof typeof TEXTS][number][0]

const CHECKS: Check[] = Object.entries(TEXTS).flatMap(([group, texts]) =>
  texts.map(([id, title, expected, why, read]) => ({ id, title, group, outcome: "passed" as const, reason: "", read, expected, why, findings: [], more: null })),
)

const SEVERITY_ORDER: Severity[] = ["critical", "high", "medium", "low"]
const NO_COUNTS: Counts = { critical: 0, high: 0, medium: 0, low: 0, accepted: 0, unknown: 0, passed: 0, notApplicable: 0 }

function countsOf(checks: Check[]): Counts {
  const found = checks.flatMap((c) => c.findings)
  const accepted = found.filter((f) => f.acceptance?.ended === "")
  const open = (s: Severity) => found.filter((f) => f.severity === s && !accepted.includes(f)).length + checks.reduce((n, c) => n + (c.more?.[s] ?? 0), 0)
  const having = (outcome: Check["outcome"]) => checks.filter((c) => c.outcome === outcome).length
  return {
    critical: open("critical"),
    high: open("high"),
    medium: open("medium"),
    low: open("low"),
    accepted: accepted.length,
    unknown: having("unknown") + checks.filter((c) => c.outcome === "finding" && c.reason !== "").length,
    passed: having("passed"),
    notApplicable: having("not_applicable"),
  }
}

type Changed = Partial<Record<CheckId, Partial<Check>>>

const passed: Partial<Check> = {}
const notApplicable = (reason: string): Partial<Check> => ({ outcome: "not_applicable", reason, read: "" })

// USUAL are the checks that do not apply to a Debian 12 host which nobody signs in
// to with a password.
const USUAL: Changed = {
  "ssh.guessing": notApplicable("Nobody can sign in over SSH with a password."),
  "kernel.userns": notApplicable("The kernel of this host has no such setting."),
}

// reportOf is the report of a Debian 12 host whose checks pass, but for those of
// changed.
function reportOf(changed: Changed, over: Partial<Report> = {}): Report {
  const checks = CHECKS.map((c) => ({ ...c, ...{ ...USUAL, ...changed }[c.id as CheckId] }))
  return { hostId: "h1", state: "checked", checking: "", checkedAt: at(3 * HOUR), nextAt: "2026-12-23T04:12:00Z", ruleSet: 1, failed: null, counts: countsOf(checks), checks, ...over }
}

// madeBefore is report as it would be, had it been made that many minutes ago.
function madeBefore(minutes: number, report: Report): Report {
  const back = Date.parse(report.checkedAt) - Date.parse(at(minutes))
  const checks = JSON.stringify(report.checks).replace(/\d{4}-\d\d-\d\dT[\d:]+Z/g, (time) => new Date(Date.parse(time) - back).toISOString().replace(".000", ""))
  return { ...report, checkedAt: at(minutes), checks: JSON.parse(checks) as Check[] }
}

// print is a fingerprint that changes with the text, 16 hex digits as the real one.
function print(text: string): string {
  let [a, b] = [2166136261, 5381]
  for (const c of text) {
    a = Math.imul(a ^ c.charCodeAt(0), 16777619) >>> 0
    b = (Math.imul(b, 33) + c.charCodeAt(0)) >>> 0
  }
  return [a, b].map((n) => n.toString(16).padStart(8, "0")).join("")
}

const NO_REMEDY: Remedy = { cause: "", text: "", page: "", scope: "admin", commands: [] }

function finding({ remedy, ...over }: Partial<Omit<Finding, "remedy">> & Pick<Finding, "title" | "severity" | "value"> & { remedy: Partial<Remedy> }): Finding {
  return {
    object: "",
    read: "",
    firstSeen: at(10 * DAY),
    seenAt: at(3 * HOUR),
    fingerprint: print(over.value),
    unconfirmed: false,
    rises: null,
    acceptance: null,
    remedy: { ...NO_REMEDY, ...remedy },
    ...over,
  }
}

function acceptance(over: Partial<Acceptance> & Pick<Acceptance, "reason" | "value">): Acceptance {
  return { until: "", by: "mia", at: at(6 * DAY), ended: "", endedAt: "", ...over }
}

const found = (...findings: Finding[]): Partial<Check> => ({ outcome: "finding", findings })
const unconfirmed = (f: Finding): Finding => ({ ...f, unconfirmed: true, seenAt: at(27 * HOUR) })
const unknown = (reason: string, ...findings: Finding[]): Partial<Check> => ({ outcome: "unknown", reason, read: "", findings: findings.map(unconfirmed) })

const TOO_SLOW = "The host did not answer in time."

// ---- Findings

const passwordSignIn = finding({
  title: "2 accounts can sign in over SSH with a password",
  severity: "high",
  value: "anna, deploy",
  read: "passwordauthentication yes; kbdinteractiveauthentication no; port 22/tcp open; anna password; deploy password",
  remedy: { cause: "password", page: "users", text: "Add a key for each account and try it. Then open **Edit hardening** and turn off **Password login**." },
})

const noBrake = finding({
  title: "Nothing slows down password guessing",
  severity: "medium",
  value: "none",
  read: "persourcepenalties absent; fail2ban not installed; CrowdSec not installed",
  remedy: { cause: "not_installed", page: "fail2ban", text: "Press **Install fail2ban**. Turning passwords off is better." },
})

const securityUpdates = finding({
  title: "12 security updates wait, the oldest for 3 days",
  severity: "medium",
  value: "curl, libcurl4, libexpat1, libgnutls30, libssl3, libxml2, linux-image-amd64, openssh-client, openssh-server, openssh-sftp-server, openssl, vim-tiny",
  read: "12 of 31 waiting updates come from the security archive; libssl3 waits since 2026-12-19",
  firstSeen: at(3 * DAY),
  rises: { severity: "high", at: at(-4 * DAY) },
  remedy: { cause: "waiting", page: "system/updates", scope: "operate", text: "The security updates are ticked. Press **Upgrade selected**." },
})

const noAutomaticUpdates = finding({
  title: "Automatic security updates do not run",
  severity: "medium",
  value: "missing",
  read: "unattended-upgrades not installed",
  remedy: { cause: "missing", page: "system", scope: "operate", text: "Press **Install unattended-upgrades**." },
})

const restartDue = finding({
  title: "A restart has been due for 3 days",
  severity: "medium",
  value: "linux-image-6.1.0-30-amd64",
  read: "running 6.1.0-28-amd64; installed 6.1.0-30-amd64; started 2026-11-02",
  firstSeen: at(3 * DAY),
  rises: { severity: "high", at: at(-11 * DAY) },
  remedy: { cause: "kernel", page: "system", scope: "operate", text: "Press **Reboot** at a time that suits." },
})

const noFirewall = finding({
  title: "No firewall closes this host's ports",
  severity: "high",
  value: "off",
  read: "ufw off; incoming open; open ports 22/tcp, 80/tcp, 443/tcp, 6379/tcp, 8080/tcp",
  remedy: { cause: "off", page: "firewall", scope: "operate", text: "Press **Add rule** for SSH first, then **Enable**." },
})

const openRedis = finding({
  object: "port:tcp/6379",
  title: "Redis (6379/tcp) is open to everybody",
  severity: "critical",
  value: "container shop/redis",
  read: "address 0.0.0.0; container shop/redis; let in by Docker's rules",
  firstSeen: at(2 * DAY),
  remedy: {
    cause: "docker",
    page: "firewall",
    scope: "operate",
    text: "In Compose publish it as 127.0.0.1:6379:6379. Or press **Enable integration**; then a published port stays closed until **Allow** on the container's page opens it.",
  },
})

const proxySocket = finding({
  object: "compose:proxy/traefik",
  title: "Container traefik can control Docker",
  severity: "high",
  value: "/var/run/docker.sock",
  read: "mount /var/run/docker.sock, read-only; runs as root",
  remedy: { cause: "socket", page: "docker", scope: "operate", text: "Remove the mount from its Compose file, or put a proxy that filters requests in between." },
  acceptance: acceptance({ value: "/var/run/docker.sock", until: "2027-01-31", reason: "Traefik reads the labels of the containers. A proxy that filters its requests comes in January." }),
})

const vpnRights = finding({
  object: "compose:vpn/wireguard",
  title: "Container wireguard has the rights of the host",
  severity: "high",
  value: "SYS_MODULE",
  read: "capabilities NET_ADMIN, SYS_MODULE; runs as root",
  remedy: { cause: "capability", page: "docker", scope: "operate", text: "Replace SYS_MODULE by a kernel module that the host loads at its start." },
  acceptance: acceptance({ value: "SYS_MODULE", reason: "It loads the WireGuard module at the first start." }),
})

// Put together here: the guard against colours takes a hash sign with digits for one.
const unit = (name: string, digits: string) => `unit:${[name, digits].join("#")}`

const backupProgram = finding({
  object: unit("backup.service", "1a2b3c4d"),
  title: "deploy can change a program that backup.service starts",
  severity: "high",
  value: "owner deploy",
  read: "path /opt/backup/run.sh; owner deploy; mode 0755",
  remedy: { cause: "elsewhere", text: "Move the program to /usr/local/sbin, owned by root, or give the unit User=deploy." },
})

const forgedSenders = finding({
  object: "interface:eth0",
  title: "eth0 accepts forged sender addresses",
  severity: "low",
  value: "0",
  read: "net.ipv4.conf.all.rp_filter 0; net.ipv4.conf.eth0.rp_filter 0",
  remedy: {
    cause: "off",
    text: "Turn the check on for every interface, now and at each start.",
    commands: [{ label: "Turn the check on", text: "echo 'net.ipv4.conf.all.rp_filter = 2' | sudo tee /etc/sysctl.d/90-rp-filter.conf && sudo sysctl -p /etc/sysctl.d/90-rp-filter.conf" }],
  },
})

const readableMemory = finding({
  title: "Programs can read each other's memory",
  severity: "low",
  value: "0",
  read: "kernel.yama.ptrace_scope 0",
  remedy: { cause: "off", page: "tuning", text: "Set **kernel.yama.ptrace_scope** to 1 and press **Review changes**." },
})

// ---- Reports (baseline.report.get)

const NO_FIREWALL = notApplicable("No firewall closes this host's ports; that finding lists the open ones.")
const NO_UFW = notApplicable("UFW is off on this host.")
const NO_DOCKER = notApplicable("Docker is not installed on this host.")

const DEFAULT: Changed = {
  "ssh.password": found(passwordSignIn),
  "ssh.guessing": found(noBrake),
  "updates.security": found(securityUpdates),
  "updates.automatic": found(noAutomaticUpdates),
  "updates.reboot": found(restartDue),
  "firewall.off": found(noFirewall),
  "ports.no-login-service": found(openRedis),
  "docker.socket-mount": found(proxySocket),
  "docker.privileged": found(vpnRights),
  "files.root-runs-writable": found(backupProgram),
  "files.setuid-unowned": unknown(TOO_SLOW),
  "net.rp-filter": found(forgedSenders),
  "kernel.ptrace": found(readableMemory),
  "ports.unplanned": NO_FIREWALL,
  "net.redirects": NO_UFW,
}

// reportDefault is a server that nobody has looked after: findings of every
// severity, two of them accepted, and checks of every outcome, as an admin reads it.
export const reportDefault = reportOf(DEFAULT)

// belowAdmin is a report as a viewer or an operator reads it: the controller
// leaves out the commands, and where a program lies that a unit starts.
function belowAdmin(report: Report): Report {
  const told = (f: Finding): Finding => ({
    ...f,
    read: f.object.startsWith("unit:") ? f.read.slice(f.read.indexOf("; ") + 2) : f.read,
    remedy: { ...f.remedy, commands: [] },
  })
  return { ...report, checks: report.checks.map((c) => ({ ...c, findings: c.findings.map(told) })) }
}

export const reportMember = belowAdmin(reportDefault)

// reportClean is an Ubuntu host without Docker, where nothing is open.
export const reportClean = reportOf({
  "os.ended": { read: "Ubuntu 24.04; last day 2029-05-31" },
  "packages.unsupported": notApplicable("On Ubuntu the command pro security-status lists such packages."),
  "packages.vendor-behind": { read: "no packages of other vendors" },
  "docker.api-tcp": NO_DOCKER,
  "docker.socket-mount": NO_DOCKER,
  "docker.privileged": NO_DOCKER,
  "net.forwarding": { read: "net.ipv4.ip_forward 0; net.ipv6.conf.all.forwarding 0" },
  "kernel.pointers": { read: "kernel.kptr_restrict 1" },
  "kernel.userns": passed,
})

// reportPartly has nothing open either, but one check did not see everything.
export const reportPartly = reportOf({
  "docker.socket-mount": { ...found(proxySocket), reason: "The host has more than 300 containers; the rest was not looked at." },
})

const REFUSED = "The host could not read this: /etc/ssh/sshd_config line 12: Bad configuration option: PermitRotLogin."
const UNREADABLE_RULES = "The firewall of this host has rules Darkpanel cannot read: ip saddr @office accept."

// reportUnknown has nothing open and twelve checks that could not be made.
export const reportUnknown = reportOf({
  "ssh.root-password": unknown(REFUSED),
  "ssh.password": unknown(REFUSED),
  "ssh.guessing": unknown(REFUSED),
  "ssh.weak-algorithms": unknown(REFUSED),
  "ssh.weak-keys": unknown(REFUSED),
  "ssh.risky-options": unknown(REFUSED),
  "sudo.passwordless": unknown(REFUSED),
  "firewall.off": unknown(UNREADABLE_RULES),
  "ports.no-login-service": unknown(UNREADABLE_RULES),
  "ports.internal-service": unknown(UNREADABLE_RULES),
  "ports.unplanned": unknown(UNREADABLE_RULES),
  "files.setuid-unowned": unknown(TOO_SLOW),
})

// reportUnconfirmed is the default one at the next check, which could not read the
// firewall: what hangs on it stays open.
export const reportUnconfirmed = reportOf({
  ...DEFAULT,
  "ssh.password": unknown(TOO_SLOW, passwordSignIn),
  "ssh.guessing": unknown(TOO_SLOW, noBrake),
  "firewall.off": unknown(TOO_SLOW, noFirewall),
  "ports.no-login-service": unknown(TOO_SLOW, openRedis),
  "ports.internal-service": unknown(TOO_SLOW),
  "ports.unplanned": unknown(TOO_SLOW),
  "net.forwarding": unknown(TOO_SLOW),
  "net.redirects": unknown(TOO_SLOW),
})

// reportMany has 62 findings of one check, of which 50 are listed.
export const reportMany = reportOf({
  "files.setuid-unowned": {
    ...found(
      ...Array.from({ length: 50 }, (_, i) => {
        const path = `/opt/legacy/bin/tool-${String(i + 1).padStart(2, "0")}`
        return finding({
          object: `file:${path}`,
          title: `${path} starts as root and belongs to no package`,
          severity: "high",
          value: "root 4755",
          read: "owner root; mode 4755; no package",
          remedy: { cause: "unowned", text: "Find out where it came from. If nobody needs it, take the bit away.", commands: [{ label: "Take the bit away", text: `sudo chmod u-s '${path}'` }] },
        })
      }),
    ),
    more: { critical: 0, high: 12, medium: 0, low: 0 },
  },
})

const failure = (over: Partial<Attempt>): Attempt => ({ at: at(2), reason: TOO_SLOW, nextAt: at(-58), ...over })
const offline = failure({ reason: "The host is offline.", nextAt: "" })
const anHourAgo = failure({ at: at(61), nextAt: at(1) })
const UNCHECKED: Partial<Report> = { checkedAt: "", nextAt: "", ruleSet: 0, counts: NO_COUNTS, checks: [] }

export const reportNever = reportOf({}, { ...UNCHECKED, state: "never" })
export const reportFirstRunning = reportOf({}, { ...UNCHECKED, state: "never", checking: "running" })
export const reportFirstFailed = reportOf({}, { ...UNCHECKED, state: "failed", failed: failure({}) })
export const reportFirstOffline = reportOf({}, { ...UNCHECKED, state: "failed", failed: offline })
export const reportFirstRetrying = reportOf({}, { ...UNCHECKED, state: "failed", failed: anHourAgo, checking: "running" })

// A host with little open, in each state a check can have.
const CALM: Changed = { "updates.reboot": found(restartDue), "kernel.ptrace": found(readableMemory) }
export const reportWaiting = reportOf(CALM, { checking: "waiting" })
export const reportRunning = reportOf(CALM, { checking: "running" })
export const reportFailed = reportOf(CALM, { failed: failure({}) })
export const reportRetrying = reportOf(CALM, { failed: anHourAgo, checking: "running" })
export const reportOffline = madeBefore(31 * HOUR, reportOf(CALM, { failed: offline }))
export const reportOld = madeBefore(4 * DAY, reportOf(CALM))
export const reportOldClean = madeBefore(4 * DAY, reportOf({}))
export const reportOldUnknown = madeBefore(4 * DAY, reportUnknown)
export const reportRevoked = madeBefore(9 * DAY, reportOf(CALM, { state: "revoked", nextAt: "" }))
export const reportRevokedNever = reportOf({}, { ...UNCHECKED, state: "revoked" })

const DEPLOY_SCRIPT = "/usr/local/bin/deploy.sh"
const ACCENTED = "/usr/local/bin/envoi-\u00e9t\u00e9.sh"

const writable = (path: string, commands: Remedy["commands"]) =>
  finding({
    object: `file:${path}`,
    title: `deploy can change ${path}`,
    severity: "high",
    value: "root deploy 0775",
    read: "owner root; group deploy; mode 0775; members deploy",
    remedy: { cause: "etc_usr", text: "Give the file to root and let nobody else write it.", commands },
  })

// reportReopened holds findings that were accepted and are open again, for each
// reason an acceptance ends, and the remedies that reportDefault has none of.
export const reportReopened = reportOf({
  "ssh.password": found({
    ...passwordSignIn,
    title: "3 accounts can sign in over SSH with a password",
    value: "anna, deploy, olga",
    read: `${passwordSignIn.read}; olga password`,
    acceptance: acceptance({ value: "anna, deploy", until: "2027-03-31", reason: "Both sign in from the office only.", ended: "changed", endedAt: at(3 * HOUR) }),
  }),
  "ssh.guessing": passed,
  "updates.security": found(
    finding({
      ...securityUpdates,
      title: "2 security updates wait, the oldest for 8 days",
      severity: "high",
      value: "libxml2, openssl",
      read: "2 of 2 waiting updates come from the security archive; openssl is held",
      firstSeen: at(8 * DAY),
      rises: null,
      remedy: {
        cause: "held",
        page: "system/updates",
        scope: "operate",
        text: "openssl is held at its version. Release it first; the security updates are then ticked. Press **Upgrade selected**.",
        commands: [{ label: "Release the package", text: "sudo apt-mark unhold openssl" }],
      },
      acceptance: acceptance({ value: "libxml2, openssl", reason: "The new version is tried on the test host first.", ended: "worse", endedAt: at(27 * HOUR) }),
    }),
  ),
  "firewall.off": found(
    finding({
      ...noFirewall,
      severity: "medium",
      read: "ufw off; incoming open; open ports 22/tcp",
      remedy: {
        cause: "off",
        page: "firewall",
        scope: "operate",
        text: "The Firewall module is turned off on this host. Turn it on, press **Add rule** for SSH first, then **Enable**.",
        commands: [{ label: "Turn the module on", text: "darkpanel module enable --host-id h1 --module-id firewall" }],
      },
    }),
  ),
  "ports.unplanned": NO_FIREWALL,
  "docker.socket-mount": found({ ...proxySocket, acceptance: { ...proxySocket.acceptance!, until: "2026-12-20", ended: "expired", endedAt: "2026-12-21T00:00:00Z" } }),
  "docker.privileged": found({ ...vpnRights, acceptance: { ...vpnRights.acceptance!, ended: "withdrawn", endedAt: at(40) } }),
  "files.root-runs-writable": found(
    writable(DEPLOY_SCRIPT, [{ label: "Give the file to root", text: `sudo chown root:root '${DEPLOY_SCRIPT}' && sudo chmod go-w '${DEPLOY_SCRIPT}'` }]),
    writable(ACCENTED, []),
  ),
  "files.setuid-unowned": {
    ...found(
      finding({
        object: "file:/opt/legacy/bin/run",
        title: "/opt/legacy/bin/run starts as root and belongs to no package",
        severity: "high",
        value: "root 4755",
        read: "owner root; mode 4755; no package",
        remedy: { cause: "unowned", text: "Find out where it came from. If nobody needs it, take the bit away.", commands: [{ label: "Take the bit away", text: "sudo chmod u-s '/opt/legacy/bin/run'" }] },
      }),
    ),
    reason: "The search did not end in /home and /var/tmp.",
  },
  "net.redirects": NO_UFW,
})

const LONG_PATH = LONG("/srv/deployments/tenant", 255)
const LONG_VALUE = `${Array.from({ length: 25 }, (_, i) => `account-${String(i).padStart(2, "0")}`).join(", ")}00`
const LONG_REASON = Array(3)
  .fill("The supplier signs in with these accounts until the new system takes over in March, and the provider's firewall in front lets in no address but those of the supplier.")
  .join(" ")
// cut is a name as a title shows it, 30 characters of it.
const cut = (name: string) => `${name.slice(0, 14)}…${name.slice(-15)}`
const LONG_COMMAND = `sudo chown root:root '${LONG_PATH}' && sudo ls -ld /srv/w`.slice(0, 300)

// worstOf is a check of a host that has more things than one looks at.
const worstOf = (severity: Severity, word: string, limit: number, things: string): Partial<Check> => ({
  ...found(
    ...Array.from({ length: 50 }, (_, i) => {
      const name = `${word}-${String(i).padStart(2, "0")}`
      const one = finding({
        object: `file:${LONG_PATH.slice(0, 255 - name.length - 1)}/${name}`,
        title: `${cut(`${name}-of-the-customer-portal-release`)} can change the programs ${cut("nightly-copy-of-the-customer-storage")} runs`,
        severity,
        value: LONG_VALUE,
        read: `owner deploy; mode 0777; members ${LONG_VALUE}`.slice(0, 300),
        remedy: { cause: "etc_usr", page: "users", text: "Give the file to root and let nobody else write it.", commands: [{ label: "Give the file to root", text: LONG_COMMAND }] },
        acceptance: severity === "low" && i === 1 ? acceptance({ value: LONG_VALUE, until: "2031-12-22", by: LONG("supplier", 64), reason: LONG_REASON }) : null,
      })
      return i % 3 === 0 ? unconfirmed(one) : one
    }),
  ),
  reason: `The host has more than ${limit} ${things}; the rest was not looked at.`,
  more: { critical: 0, high: 0, medium: 0, low: 0, [severity]: limit - 50 },
})

// reportWorst is a host that invents as much as a report can hold.
export const reportWorst = reportOf({
  "accounts.empty-password": worstOf("critical", "guest", 500, "accounts"),
  "accounts.uid0": worstOf("critical", "root", 500, "accounts"),
  "accounts.weak-hash": worstOf("medium", "account", 500, "accounts"),
  "sudo.passwordless": worstOf("high", "service", 500, "accounts"),
  "files.root-runs-writable": worstOf("low", "program", 200, "such files"),
  "files.setuid-unowned": worstOf("high", "tool", 500, "such files"),
})

// ---- Hosts (baseline.report.list)

function rowOf(hostName: string, { state, checking, checkedAt, failed, counts, checks }: Report, over: Partial<Row> = {}): Row {
  const open = checks.flatMap((c) => c.findings).filter((f) => f.acceptance?.ended !== "")
  const worst = SEVERITY_ORDER.flatMap((s) => open.filter((f) => f.severity === s))[0]
  return {
    hostId: hostName,
    hostName,
    state,
    checking,
    checkedAt,
    lastSeenAt: at(0),
    failed,
    counts,
    worst: worst === undefined ? null : { title: worst.title, severity: worst.severity, unconfirmed: worst.unconfirmed },
    ...over,
  }
}

export const fleetDefault: Row[] = [
  rowOf("api-1", reportClean),
  rowOf("cache-1", reportUnknown),
  rowOf("db-1", reportReopened, { checkedAt: at(5 * HOUR) }),
  rowOf("edge-1", reportRunning),
  rowOf("web-1", reportDefault),
  rowOf("web-2", reportUnconfirmed, { checkedAt: at(40) }),
]

export const fleetOne: Row[] = [rowOf("web-1", reportDefault)]

// Hosts whose last report is older than two days.
export const fleetOld: Row[] = [
  rowOf("api-1", reportOldClean),
  rowOf("cache-1", reportOldUnknown),
  rowOf("edge-1", reportOld),
  rowOf("web-1", reportDefault, { checkedAt: at(3 * DAY) }),
]

// fleetUnchecked has a host for each reason why there is no report that counts.
// Those named in fleetOffline are offline.
export const fleetUnchecked: Row[] = [
  rowOf("build-1", reportNever),
  rowOf("build-2", reportNever, { lastSeenAt: at(2 * DAY) }),
  rowOf("build-3", reportNever, { checking: "waiting" }),
  rowOf("db-2", reportFirstFailed),
  rowOf("legacy-1", reportNever, { state: "old_agent" }),
  rowOf("lab-1", reportDefault, { state: "off", checkedAt: at(12 * DAY) }),
  rowOf("mail-1", reportNever, { state: "pending", lastSeenAt: "" }),
  rowOf("old-1", reportRevoked),
]
export const fleetOffline = ["build-2"]

export const fleetWorst: Row[] = Array.from({ length: 200 }, (_, i) =>
  rowOf(LONG(`tenant-${String(i).padStart(3, "0")}`, 64), i % 5 === 4 ? reportFirstFailed : i % 5 === 3 ? reportUnknown : i % 5 === 2 ? reportOld : reportWorst, {
    hostId: `h${i}`,
  }),
)

// ---- Plans (baseline.finding.accept and baseline.finding.reopen)

const planOf = (action: string, ...lines: string[]): Plan => ({
  planId: "p1",
  hostId: null,
  action,
  version: 1,
  inputHash: print(action),
  diff: lines.map((l) => ({ op: l.charAt(0), text: l.slice(2) })),
  guards: [],
  expiresAt: at(-10),
  confirmation: null,
})

export const acceptPlan = planOf(
  "baseline.finding.accept",
  '+ Accept "2 accounts can sign in over SSH with a password" on web-1 (high)',
  "  value: anna, deploy",
  "  until the end of 31 January 2027 (UTC)",
  "  ends earlier when this changes or becomes more severe",
  "  reason: Both sign in from the office only, and the provider's firewall lets in no other address.",
)

export const changePlan = planOf(
  "baseline.finding.accept",
  '+ Accept "Container traefik can control Docker" on web-1 (high)',
  "  value: /var/run/docker.sock",
  "- until the end of 31 January 2027 (UTC)",
  "+ until the end of 31 March 2027 (UTC)",
  "  ends earlier when this changes or becomes more severe",
  "- reason: Traefik reads the labels of the containers. A proxy that filters its requests comes in January.",
  "+ reason: Traefik reads the labels of the containers. The proxy that filters its requests comes in March.",
)

export const withdrawPlan = planOf(
  "baseline.finding.reopen",
  '- Accept "Container traefik can control Docker" on web-1 (high)',
  "  value: /var/run/docker.sock",
  "  until the end of 31 January 2027 (UTC)",
  "  reason: Traefik reads the labels of the containers. A proxy that filters its requests comes in January.",
)
