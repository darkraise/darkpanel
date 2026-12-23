// The M12 fixture data: what the backups, databases, stacks, image update and
// registry sign-in reads answer, in their API shapes, for the state boards, the
// unit tests and the e2e mock API. Each worst case holds what spec UX-10 asks a
// page to hold: 200 plans, 500 snapshots, 50 commits behind and 60-character
// names (40 for plan slugs and stack names, whose patterns stop there), or the
// most that the action itself allows. A test holds every export to the schema of
// the action that answers it.

import type { Change, Plan } from "@/api/types"

import restoreTexts from "./backups/restore-texts.json" with { type: "json" }

const NOW = "2026-12-12T09:40:00Z"
const LONG = (prefix: string, length: number) => (prefix + "-segment".repeat(Math.ceil(length / 8))).slice(0, length)
const at = (minutesAgo: number) => new Date(Date.parse(NOW) - minutesAgo * 60_000).toISOString().replace(".000", "")
// hex is a stable pseudo-random hex text, so hashes and digests look real.
function hex(seed: number, length: number): string {
  let x = (seed * 2654435761) >>> 0
  let out = ""
  for (let i = 0; i < length; i++) {
    x = (Math.imul(x, 1103515245) + 12345) >>> 0
    out += "0123456789abcdef"[(x >>> 16) & 15]
  }
  return out
}

export const m12Now = NOW

// ---- Destinations (backups.destination.list)

export interface M12Destination {
  id: string
  name: string
  kind: "s3" | "b2" | "sftp"
  location: string
  credentialsVersion: number
  hosts: string[]
  outOfDate: string[]
  newerCredentials?: string[]
  credentialsWithheld?: string[]
  withoutPassword?: string[]
  elsewhere?: string[]
  cannotForget?: string[]
  settingUp?: string[]
  createdAt: string
  s3?: { endpoint: string; bucket: string; prefix: string; region: string; accessKeyId: string; secretKeyStored: boolean } | null
  b2?: { bucket: string; prefix: string; region: string; keyId: string; applicationKeyStored: boolean } | null
  sftp?: { host: string; port: number; user: string; basePath: string; knownHosts: string; publicKey: string } | null
}

export const sftpPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIM2kq7vXg4yJm0cS9fQbWZ1n3pR8tL6uH5dE2aYxKc0B darkpanel-backups"

export const sftpKnownHosts = "[u12345.your-storagebox.de]:23 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEICWsHyHGuBV5JLd1kUQ8xT2bN4mRz0pVq7sYw3LcFa"

export const destinationsDefault: M12Destination[] = [
  {
    id: "dst-01",
    name: "Offsite S3",
    kind: "s3",
    location: "s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel",
    credentialsVersion: 2,
    hosts: ["web-1", "db-1"],
    outOfDate: [],
    createdAt: at(60 * 24 * 30),
    s3: { endpoint: "https://s3.eu-central-1.amazonaws.com", bucket: "acme-backups", prefix: "darkpanel", region: "eu-central-1", accessKeyId: "AKIAIOSFODNN7EXAMPLE", secretKeyStored: true },
  },
  {
    id: "dst-02",
    name: "Backblaze archive",
    kind: "b2",
    location: "s3:https://s3.us-west-004.backblazeb2.com/acme-archive/hosts",
    credentialsVersion: 1,
    hosts: ["web-1"],
    outOfDate: ["web-1"],
    createdAt: at(60 * 24 * 12),
    b2: { bucket: "acme-archive", prefix: "hosts", region: "us-west-004", keyId: "0045f0c1e2d3b4a0000000001", applicationKeyStored: true },
  },
  {
    id: "dst-03",
    name: "Storage box",
    kind: "sftp",
    location: "sftp:u12345@u12345.your-storagebox.de:/backups",
    credentialsVersion: 1,
    hosts: [],
    outOfDate: [],
    createdAt: at(60 * 24 * 2),
    sftp: { host: "u12345.your-storagebox.de", port: 23, user: "u12345", basePath: "/backups", knownHosts: sftpKnownHosts, publicKey: sftpPublicKey },
  },
]

// destinationsRestored has hosts in every state, most of them as a controller
// that was restored from an older backup finds them. At the first destination
// app-2 says that its repository lies elsewhere, web-1 was set up after the
// backup, db-1 was sent a newer key, mail-1 has yet to be sent the current one,
// and new-1 is being set up. At the second, old-1 is revoked.
export const destinationsRestored: M12Destination[] = [
  {
    ...destinationsDefault[0]!,
    hosts: ["app-1", "app-2", "db-1", "mail-1", "web-1"],
    outOfDate: ["mail-1"],
    newerCredentials: ["db-1", "web-1"],
    credentialsWithheld: ["app-2", "web-1"],
    withoutPassword: ["app-2", "web-1"],
    elsewhere: ["app-2"],
    settingUp: ["new-1"],
  },
  {
    ...destinationsDefault[1]!,
    hosts: ["old-1", "web-1"],
    outOfDate: ["old-1", "web-1"],
    credentialsWithheld: ["web-1"],
    withoutPassword: ["web-1"],
    cannotForget: ["old-1"],
  },
  { ...destinationsDefault[2]!, hosts: ["db-1", "mail-1"], newerCredentials: ["db-1", "mail-1"] },
]

export interface M12PlanLine {
  op: "+" | "-" | " "
  text: string
}

// planRestored is the plan of the first edit of the destination at the top
// after the restore, with its key entered.
export const planRestored: M12PlanLine[] = [
  { op: "-", text: "s3 destination Offsite S3: s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel" },
  { op: "+", text: "s3 destination Offsite S3: s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel" },
  { op: " ", text: "credentials version 2 to 4" },
  { op: " ", text: "used by app-1, app-2, db-1, mail-1, web-1, new-1" },
  { op: " ", text: "not sent to app-2, web-1: no setup of its repository here by an admin stands" },
  { op: " ", text: "sent to new-1 too once change 01KD4T2W8ZC5N9V3H7Q1RJ6XME, a setup of its repository that has not ended, completes; name the host in withhold if it is not to have them" },
  { op: "+", text: "sent to app-1, db-1, mail-1 from now on: the controller knows of its setup from the backup it was restored from; name the host in withhold if its repository was given up after that" },
  { op: " ", text: "undone by restoring the previous settings and secrets as a new credentials version" },
]

// planWithheld is the plan of the same edit that leaves db-1 out.
export const planWithheld: M12PlanLine[] = [
  ...planRestored.slice(0, 2),
  { op: " ", text: "credentials version 2 to 3" },
  ...planRestored.slice(3, 6),
  { op: "+", text: "sent to app-1, mail-1 from now on: the controller knows of its setup from the backup it was restored from; name the host in withhold if its repository was given up after that" },
  { op: "-", text: "sent to db-1 no more, until an admin sets its repository up again; an undo does not change that" },
  { op: " ", text: "undone by restoring the previous settings and secrets as a new credentials version" },
]

// withholdRefusal is what the controller says at /withhold/<n> of a host that
// gave its repository up while the form was open.
export const withholdRefusal = "is no host that uses the destination"

// newKeyPairRefusal is what the controller says at /newKeyPair of an edit that
// keeps the key of the last of these destinations.
export const newKeyPairRefusal =
  "newer credentials than the controller's are on db-1, mail-1, by the word of the hosts, as after the controller was restored from a backup: make a new key pair and add its public key to the server, or name in withhold a host that is to be sent none"

// Destination test results (backups.destination.test), in words (UX-2).
export const destinationTests = [
  { result: "reachable", status: "ok", text: "Reachable: the destination accepted the credentials from web-1" },
  { result: "unauthorised", status: "error", text: "Unauthorised: the destination refused the credentials from web-1" },
  { result: "host_key_mismatch", status: "error", text: "Host key mismatch: the server's key as web-1 sees it is not the stored one" },
  { result: "unreachable", status: "warn", text: "Unreachable: web-1 could not connect to the destination" },
] as const

// ---- Repositories (backups.repo.list)

// locationRefusal is what the controller says at /location of a password for a
// repository that web-1 has under another name than the controller looks for.
export const locationRefusal = "web-1 says that its repository is the one named old-name, not web-1; enter the password and the location that its recovery kit names"

export interface M12Repo {
  destination: string
  destinationName: string
  kind: string
  location?: string
  credentialsVersion: number
  size: number
  snapshots: number
  lastCheck: string | null
  createdAt: string
}

export const reposDefault: M12Repo[] = [
  {
    destination: "dst-01",
    destinationName: "Offsite S3",
    kind: "s3",
    location: "s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel/web-1",
    credentialsVersion: 2,
    size: 18_734_000_000,
    snapshots: 142,
    lastCheck: at(60 * 9),
    createdAt: at(60 * 24 * 30),
  },
]

// reposWorst is a host with three repositories: destination names of 48
// characters, credentials older than the destination's, a size not read yet.
export const reposWorst: M12Repo[] = destinationsDefault.map((d, i) => ({
  destination: d.id,
  destinationName: LONG(d.name, 48),
  kind: d.kind,
  location: `${d.location}/${"nightly-".repeat(8)}web-1`,
  credentialsVersion: i === 0 ? 1 : d.credentialsVersion,
  size: i === 2 ? 0 : 18_734_000_000 * (i + 1),
  snapshots: i === 2 ? 0 : 500,
  lastCheck: i === 0 ? at(60 * 9) : null,
  createdAt: at(60 * 24 * 30),
}))

// The recovery kit (backups.repo.init, backups.repo.reveal).
export const recoveryKit = {
  location: "s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel/web-1",
  password: "tide-ochre-lantern-48-frost-velvet-quarry-91",
  resticVersion: "0.20.0",
  restoreCommand: "RESTIC_PASSWORD='<password>' restic -r s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel/web-1 restore latest --tag run,kind:files --target /restore",
  alsoNeeded: "the access key AKIAIOSFODNN7EXAMPLE and its secret key for https://s3.eu-central-1.amazonaws.com; the command restores one snapshot, the newest of files. Each backup plan has files snapshots of its own, and volumes and database dumps have theirs: to list them, put snapshots --tag run in place of restore and what follows it; to restore another, put its id in place of latest --tag run,kind:files",
}

// recoveryKitUnchanged is the kit of a repository set up again with the password
// the controller already held, which it does not show a second time.
export const recoveryKitUnchanged = { ...recoveryKit, password: "" }

// ---- Plans (backups.plan.list) and runs (backups.run.list)

export interface M12Retention {
  last?: number
  hourly?: number
  daily?: number
  weekly?: number
  monthly?: number
  yearly?: number
}

export interface M12Plan {
  slug: string
  repo: string
  sources: { paths?: string[]; volumes?: { name: string; stopContainers?: boolean }[]; instances?: string[] }
  excludes: string[]
  schedule: string
  scheduleText: string
  randomDelaySeconds: number
  retention: M12Retention
  timeoutSeconds: number
  enabled: boolean
  createdAt: string
  nextRun?: string
  lastRunState?: "succeeded" | "partial" | "failed" | "skipped"
  lastRunAt?: string
  running: boolean
}

const RETAIN: M12Retention = { daily: 7, weekly: 4, monthly: 6 }

export const plansDefault: M12Plan[] = [
  {
    slug: "nightly-files",
    repo: "dst-01",
    sources: { paths: ["/etc", "/srv/www"], volumes: [{ name: "shop_uploads", stopContainers: false }] },
    excludes: ["*.tmp", "/srv/www/cache"],
    schedule: "*-*-* 02:30",
    scheduleText: "Daily at 02:30, up to 15 minutes later",
    randomDelaySeconds: 900,
    retention: RETAIN,
    timeoutSeconds: 7200,
    enabled: true,
    createdAt: at(60 * 24 * 30),
    nextRun: "2026-12-13T02:34:00Z",
    lastRunState: "succeeded",
    lastRunAt: at(60 * 7),
    running: false,
  },
  {
    slug: "databases",
    repo: "dst-01",
    sources: { instances: ["shop-db", "analytics"] },
    excludes: [],
    schedule: "*-*-* 03:15",
    scheduleText: "Daily at 03:15",
    randomDelaySeconds: 0,
    retention: { last: 3, daily: 14 },
    timeoutSeconds: 3600,
    enabled: true,
    createdAt: at(60 * 24 * 20),
    nextRun: "2026-12-13T03:15:00Z",
    lastRunState: "failed",
    lastRunAt: at(60 * 6),
    running: false,
  },
  {
    slug: "grafana-volume",
    repo: "dst-01",
    sources: { volumes: [{ name: "grafana_data", stopContainers: true }] },
    excludes: [],
    schedule: "Sun *-*-* 04:00",
    scheduleText: "Every Sunday at 04:00",
    randomDelaySeconds: 0,
    retention: { weekly: 8 },
    timeoutSeconds: 1800,
    enabled: true,
    createdAt: at(60 * 24 * 10),
    nextRun: "2026-12-13T04:00:00Z",
    lastRunState: "partial",
    lastRunAt: at(60 * 24 * 6),
    running: false,
  },
]

export const plansRunning: M12Plan[] = plansDefault.map((p, i) => (i === 0 ? { ...p, running: true } : p))

// plansWorst is 200 plans with 40-character slugs, every last-run state.
const RUN_STATES = ["succeeded", "succeeded", "partial", "failed", "skipped"] as const
export const plansWorst: M12Plan[] = Array.from({ length: 200 }, (_, i) => ({
  ...plansDefault[0]!,
  slug: LONG(`plan-${String(i).padStart(3, "0")}`, 40),
  sources: {
    paths: [`/srv/${LONG(`tenant-${i}`, 60)}`, "/etc"],
    volumes: [{ name: LONG(`volume-${String(i).padStart(3, "0")}`, 60), stopContainers: i % 4 === 0 }],
    instances: i % 3 === 0 ? ["shop-db"] : [],
  },
  lastRunState: RUN_STATES[i % RUN_STATES.length],
  running: i === 1,
}))

export interface M12SnapshotRun {
  id?: string
  kind: "files" | "volume" | "db"
  source: string
  files: number
  bytesAdded: number
  state: "succeeded" | "partial" | "failed"
  errorCode?: string
  cause?: string
}

export interface M12Run {
  id: string
  plan: string
  start: string
  end: string
  state: "succeeded" | "partial" | "failed" | "skipped"
  snapshots: M12SnapshotRun[]
  errorCode?: string
  cause?: string
  nextDue?: string
}

export const runsDefault: M12Run[] = [
  {
    id: "01JF00000000000000000RUN03",
    plan: "databases",
    start: at(60 * 6),
    end: at(60 * 6 - 2),
    state: "failed",
    snapshots: [
      { id: "4f9c2a1b", kind: "db", source: "shop-db/shop", files: 1, bytesAdded: 48_200_000, state: "succeeded" },
      { kind: "db", source: "analytics/events", files: 0, bytesAdded: 0, state: "failed", errorCode: "backups.no_space", cause: "pg_dump: could not write to output: no space left on device" },
    ],
    errorCode: "backups.no_space",
    cause: "pg_dump: could not write to output: no space left on device",
    nextDue: "2026-12-13T03:15:00Z",
  },
  {
    id: "01JF00000000000000000RUN02",
    plan: "nightly-files",
    start: at(60 * 7),
    end: at(60 * 7 - 11),
    state: "succeeded",
    snapshots: [
      { id: "a81d33e0", kind: "files", source: "/etc, /srv/www", files: 48_211, bytesAdded: 312_000_000, state: "succeeded" },
      { id: "c02e9f17", kind: "volume", source: "volume shop_uploads", files: 9_904, bytesAdded: 21_500_000, state: "succeeded" },
    ],
    nextDue: "2026-12-13T02:34:00Z",
  },
]

// The next runs of a schedule (backups.schedule.check).
export const scheduleNext = { next: ["2026-12-13T02:30:00Z", "2026-12-14T02:30:00Z", "2026-12-15T02:30:00Z"] }

// ---- Snapshots (backups.snapshot.list, backups.snapshot.ls)

export interface M12Snapshot {
  id: string
  time: string
  plan?: string
  kind: "files" | "volume" | "db"
  source: string
  size: number
  preRestoreOf?: string
  otherHost?: boolean
  incomplete?: boolean
  unconfirmed?: boolean
  superuserNeeded?: string
}

export const snapshotsDefault: M12Snapshot[] = [
  { id: "a81d33e0f2c4", time: at(60 * 7), plan: "nightly-files", kind: "files", source: "/etc, /srv/www", size: 4_210_000_000 },
  { id: "c02e9f17b8a1", time: at(60 * 7), plan: "nightly-files", kind: "volume", source: "volume shop_uploads", size: 1_380_000_000 },
  { id: "4f9c2a1b7d55", time: at(60 * 6), plan: "databases", kind: "db", source: "shop-db/shop", size: 48_200_000 },
  { id: "9e7b1c04aa3f", time: at(60 * 30), kind: "files", source: "/srv/www", size: 3_990_000_000, preRestoreOf: "nightly-files" },
]

// snapshotsShared are those of two hosts that use one repository and whose
// plans have the same name.
export const snapshotsShared: M12Snapshot[] = [
  { ...snapshotsDefault[0]!, id: "e3b0c44298fc", otherHost: true },
  snapshotsDefault[0]!,
]

// snapshotsIncomplete follow runs that could not read every file.
export const snapshotsIncomplete: M12Snapshot[] = [
  { ...snapshotsDefault[0]!, incomplete: true },
  { ...snapshotsDefault[1]!, incomplete: true },
  { ...snapshotsDefault[0]!, id: "5c0d7e21b9f6", time: at(60 * 31) },
]

// snapshotsRebuilt is what a rebuilt host lists after it attached its old
// repository: it has no record of whether the dumps from before finished.
export const snapshotsRebuilt: M12Snapshot[] = [
  snapshotsDefault[0]!,
  { ...snapshotsDefault[2]!, unconfirmed: true },
  { id: "7d20b6ce91f8", time: at(60 * 6), plan: "databases", kind: "db", source: "shop-db globals", size: 4_100, unconfirmed: true },
]

// snapshotsRefused has a dump of which PostgreSQL refused something in its last
// restore.
export const snapshotsRefused: M12Snapshot[] = snapshotsDefault.map((s) => (s.kind === "db" ? { ...s, superuserNeeded: restoreTexts.failures.superuser.superuserNeeded } : s))

const KINDS = ["files", "volume", "db"] as const
// snapshotsWorst is 500 snapshots with 60-character sources; a read answers
// 200 of them at a time.
export const snapshotsWorst: M12Snapshot[] = Array.from({ length: 500 }, (_, i) => {
  const kind = KINDS[i % 3]!
  return {
    id: hex(i + 1, 12),
    time: at(60 * i),
    plan: LONG(`plan-${String(i % 200).padStart(3, "0")}`, 40),
    kind,
    source: kind === "db" ? `shop-db/${LONG(`tenant_${i}`, 51)}` : LONG(kind === "files" ? `/srv/tenant-${i}` : `volume tenant-${i}`, 60),
    size: 1_000_000 * (i + 1),
  }
})

export interface M12Entry {
  name: string
  type: string
  size: number
  mtime: string
}

export const snapshotLs = {
  path: "/srv/www/shop",
  entries: [
    { name: "config", type: "dir", size: 0, mtime: at(60 * 24 * 3) },
    { name: "public", type: "dir", size: 0, mtime: at(60 * 24 * 1) },
    { name: "docker-compose.yml", type: "file", size: 2_418, mtime: at(60 * 24 * 9) },
    { name: ".env.example", type: "file", size: 611, mtime: at(60 * 24 * 40) },
    { name: "current", type: "symlink", size: 0, mtime: at(60 * 24 * 1) },
  ] as M12Entry[],
}

// ---- Restores (backups.restore.copy, backups.restore.inplace)

export interface M12Restore {
  id: string
  snapshot: string
  paths: string[]
  path: string
  size: number
  createdAt: string
}

const RESTORES = "/var/lib/darkpanel-data/restores"
export const restoreCopyResult: M12Restore = {
  id: "01JF0000000000000000RESTOR",
  snapshot: "a81d33e0f2c4",
  paths: ["/srv/www/shop/config"],
  path: `${RESTORES}/01JF0000000000000000RESTOR`,
  size: 312_000_000,
  createdAt: at(12),
}
export const restoreInplaceResult = { snapshot: "a81d33e0f2c4", kind: "files", targets: ["/srv/www/shop/config"], preRestoreSnapshot: "9e7b1c04aa3f" }
// A dump loaded into a new database replaces nothing, so it has no
// pre-restore snapshot.
export const restoreNewDatabaseResult = { snapshot: "4f9c2a1b7d55", kind: "database", targets: ["shop-db/shop_restored"] }
export const restoreEmptyViewsResult = { snapshot: "4f9c2a1b7d55", kind: "database", targets: ["shop-db/shop"], preRestoreSnapshot: "9e7b1c04aa3f", viewsNotFilled: ["public.monthly_sales", "reports.stock"] }
export const restoreNoSpace = {
  code: "backups.no_space",
  detail: `the copy needs 4015 MiB and ${RESTORES} has 1126 MiB free, of which a restore leaves 1024 MiB`,
}

// How the agent plans, refuses and ends the restore of a PostgreSQL database, in
// its own words: TestWebTexts of internal/modules/backups writes them.
export const { plans: restorePlans, refusals: restoreRefusals, failures: restoreFailures } = restoreTexts

// The restored copies still on the host (backups.restore.list).
export const restoresDefault: M12Restore[] = [
  restoreCopyResult,
  { id: "01JF0000000000000000DVMP01", snapshot: "4f9c2a1b7d55", paths: [], path: `${RESTORES}/01JF0000000000000000DVMP01/shop-db/shop.pgdump`, size: 48_200_000, createdAt: at(60 * 24 * 3) },
]
export const restoresWorst: M12Restore[] = Array.from({ length: 12 }, (_, i) => {
  const id = `01JF000000000000000WRST${String(i).padStart(3, "0")}`
  return {
    id,
    snapshot: hex(i + 600, 12),
    paths: i % 2 === 0 ? [] : Array.from({ length: 100 }, (_, n) => `/srv/${LONG(`tenant-${n}`, 60)}`),
    path: i % 3 === 0 ? `${RESTORES}/${id}/shop-db/${LONG("tenant", 56)}.pgdump` : `${RESTORES}/${id}`,
    size: 9_400_000_000 * (i + 1),
    createdAt: at(60 * 24 * i),
  }
})

// ---- Databases (databases.instance.list, databases.instance.get)

export interface M12Instance {
  name: string
  engine: "postgres" | "mysql"
  major: string
  image: string
  version: string
  state: string
  health: string
  dataBytes: number | null
  dataBytesNote?: string
  loopbackPort?: number
  lastDump: string
  update: { autoUpdateStart: string; autoUpdateEnd: string }
  createdAt: string
}

export interface M12KeptVolume {
  name: string
  instance: string
  createdAt: string
}

const OFF = { autoUpdateStart: "", autoUpdateEnd: "" }

export interface M12Offered {
  engine: "postgres" | "mysql"
  major: string
}

export const instancesDefault: { instances: M12Instance[]; keptVolumes: M12KeptVolume[]; offered: M12Offered[] } = {
  instances: [
    { name: "shop-db", engine: "postgres", major: "17", image: "postgres:17", version: "17.2", state: "running", health: "healthy", dataBytes: 812_000_000, loopbackPort: 15432, lastDump: at(60 * 6), update: { autoUpdateStart: "03:00", autoUpdateEnd: "05:00" }, createdAt: at(60 * 24 * 20) },
    { name: "analytics", engine: "mysql", major: "8.4", image: "mysql:8.4", version: "8.4.3", state: "running", health: "healthy", dataBytes: 2_340_000_000, lastDump: "", update: OFF, createdAt: at(60 * 24 * 9) },
  ],
  keptVolumes: [{ name: "darkpanel-db-legacy-data", instance: "legacy", createdAt: at(60 * 24 * 60) }],
  offered: [
    ...["15", "16", "17", "18", "19"].map((major) => ({ engine: "postgres" as const, major })),
    ...["8.4", "9.7"].map((major) => ({ engine: "mysql" as const, major })),
  ],
}

export const instancesUnhealthy: M12Instance[] = [
  { ...instancesDefault.instances[0]!, health: "unhealthy" },
  { ...instancesDefault.instances[1]!, state: "exited", health: "", dataBytes: null, dataBytesNote: "the instance is not running" },
]

export interface M12InstanceDetail {
  name: string
  engine: string
  host: string
  port: number
  databases: { name: string; bytes: number }[]
  users: { name: string; role?: "superuser" | "temporary"; grants: { database: string; access: string }[] }[]
}

export const instanceDetail: M12InstanceDetail = {
  name: "shop-db",
  engine: "postgres",
  host: "darkpanel-db-shop-db",
  port: 5432,
  databases: [
    { name: "shop", bytes: 790_000_000 },
    { name: "shop_staging", bytes: 22_000_000 },
  ],
  users: [
    { name: "shop", grants: [{ database: "shop", access: "owner" }] },
    { name: "reporting", grants: [{ database: "shop", access: "read-only" }, { database: "shop_staging", access: "read-only" }] },
  ],
}

const LEFT_USER = "darkpanel-restore-01KD4T2W8ZC5N9V3H7Q1RJ6XME"

// instanceDetailMarked has users that are no ordinary ones: a superuser made by
// hand, and one that a restore could not remove.
export const instanceDetailMarked: M12InstanceDetail = {
  ...instanceDetail,
  users: [
    ...instanceDetail.users,
    { name: "dba", role: "superuser", grants: instanceDetail.databases.map((d) => ({ database: d.name, access: "owner" })) },
    { name: LEFT_USER, role: "temporary", grants: [{ database: "shop", access: "owner" }] },
  ],
}

// The owner's password, shown once (databases.instance.create).
export const instanceCreated = {
  connectionString: "postgresql://shop:Qm7vT2xLp9cR4wZ8nB3kH6yF@darkpanel-db-shop-db:5432/shop",
  password: "Qm7vT2xLp9cR4wZ8nB3kH6yF",
}

// A user's new password, shown once (databases.user.create,
// databases.user.reset-password).
export const userPassword = { name: "shop-db", user: "reporting", password: "Zt4mK8sVq1xWc6Yb3NfHj9Ld" }

export const superuserPassword = { user: "postgres", password: "Hn5rP2wTz7eXa9Gk4UvBs8Dq" }

// 30 instances with the longest names, in every state, and 12 kept volumes.
export const instancesWorst: typeof instancesDefault = {
  ...instancesDefault,
  instances: Array.from({ length: 30 }, (_, i): M12Instance => {
    const up = i % 5 !== 3
    return {
      ...instancesDefault.instances[i % 2]!,
      name: `tenant-${String(i).padStart(2, "0")}-${"x".repeat(21)}`,
      state: up ? (i % 5 === 4 ? "restarting" : "running") : i % 2 === 0 ? "missing" : "exited",
      health: up ? ["healthy", "unhealthy", "starting"][i % 3]! : "",
      dataBytes: up && i % 7 !== 6 ? 9_400_000_000_000 : null,
      ...(up && i % 7 !== 6 ? {} : { dataBytesNote: up ? "the size could not be read: the engine did not answer within 10 s" : "the instance is not running" }),
      loopbackPort: 15432 + i,
    }
  }),
  keptVolumes: Array.from({ length: 12 }, (_, i) => {
    const instance = `former-${String(i).padStart(2, "0")}-${"x".repeat(21)}`
    return { name: `darkpanel-db-${instance}-data`, instance, createdAt: at(60 * 24 * i) }
  }),
}

const LONGEST = (i: number) => `tenant_${String(i).padStart(2, "0")}_${"segment".repeat(8)}`.slice(0, 63)

// Names of 63 characters, a user of every database, one of none, and names
// made by hand that the module's actions do not take.
export const instanceDetailWorst: M12InstanceDetail = {
  ...instanceDetail,
  databases: [...Array.from({ length: 20 }, (_, i) => ({ name: LONGEST(i), bytes: 9_400_000_000 * (i + 1) })), { name: "Legacy-Shop", bytes: 8_000_000 }],
  users: [
    { name: LONGEST(0), grants: Array.from({ length: 20 }, (_, i) => ({ database: LONGEST(i), access: i === 0 ? "owner" : "read-only" })) },
    { name: LONGEST(1), grants: [] },
    { name: "App-User", grants: [{ database: "Legacy-Shop", access: "read-only" }] },
    { name: LONGEST(2), role: "superuser", grants: Array.from({ length: 20 }, (_, i) => ({ database: LONGEST(i), access: "owner" })) },
    { name: LEFT_USER, role: "temporary", grants: Array.from({ length: 20 }, (_, i) => ({ database: LONGEST(i), access: "read-only" })) },
  ],
}

// ---- Stacks (stacks.stack.list, stacks.stack.get)

export interface M12AutoAttempt {
  commit: string
  result: "started" | "succeeded" | "failed" | "refused"
  code: string
  changeId: string
  at: string
}

export interface M12Stack {
  name: string
  repository: string
  branch: string
  subdirectory: string
  composeFiles: string[]
  profiles: string[]
  auth: "none" | "token" | "key"
  pollMinutes: number
  healthWaitMinutes: number
  autoDeploy: boolean
  trusted: boolean
  hostKey?: "Host key pinned" | "Host key trusted on first use"
  createdAt: string
  deployed: string
  deployedAt: string
  head: string
  behind: number | null
  running: number | null
  containers: number | null
  fetchedAt: string
  fetchResult: "" | "ok" | "auth_failed" | "host_key_mismatch" | "timeout" | "unreachable"
  auto: M12AutoAttempt | null
  autoDue: boolean
}

function stack(over: Partial<M12Stack> & Pick<M12Stack, "name" | "repository">): M12Stack {
  return {
    branch: "main",
    subdirectory: "",
    composeFiles: ["compose.yaml"],
    profiles: [],
    auth: "key",
    pollMinutes: 5,
    healthWaitMinutes: 2,
    autoDeploy: false,
    trusted: false,
    hostKey: "Host key pinned",
    createdAt: at(60 * 24 * 14),
    deployed: hex(3, 40),
    deployedAt: at(60 * 20),
    head: over.behind ? hex(21, 40) : hex(3, 40),
    behind: 0,
    running: 3,
    containers: 3,
    fetchedAt: at(3),
    fetchResult: "ok",
    auto: null,
    autoDue: false,
    ...over,
  }
}

export const stacksDefault: M12Stack[] = [
  stack({ name: "shop", repository: "git@github.com:acme/shop-deploy.git", autoDeploy: true }),
  stack({ name: "monitoring", repository: "https://gitlab.com/acme/monitoring.git", auth: "token", hostKey: undefined, behind: 3, running: 4, containers: 4 }),
  stack({ name: "traefik", repository: "git@github.com:acme/edge.git", trusted: true, hostKey: "Host key trusted on first use", running: 1, containers: 1 }),
]

export const stacksBehind: M12Stack[] = [
  stack({
    name: "shop",
    repository: "git@github.com:acme/shop-deploy.git",
    autoDeploy: true,
    head: hex(21, 40),
    behind: 4,
    auto: { commit: hex(21, 40), result: "refused", code: "stacks.restricted", changeId: "", at: at(4) },
  }),
]

// stacksWorst is 40-character names, 60-character repositories and a stack 50
// or more commits behind (the read caps the count at 50).
export const stacksWorst: M12Stack[] = Array.from({ length: 30 }, (_, i) =>
  stack({
    name: LONG(`stack-${String(i).padStart(2, "0")}`, 40),
    repository: `git@github.com:${LONG(`acme/${i}`, 60 - 19)}.git`,
    behind: i === 0 ? 50 : i % 5,
    running: i % 7 === 3 ? 1 : 3,
    fetchResult: i % 9 === 4 ? "timeout" : "ok",
  }),
)

// ---- One stack (stacks.stack.get)

const commitsBehind = [
  { hash: hex(21, 40), subject: "Raise the worker count to 4", author: "Mira Lind", date: at(30) },
  { hash: hex(22, 40), subject: "Pin redis to 7.4.1", author: "Mira Lind", date: at(55) },
  { hash: hex(23, 40), subject: "Add the healthcheck to the api service", author: "Jon Ortega", date: at(140) },
  { hash: hex(24, 40), subject: "Move uploads to the data directory", author: "Jon Ortega", date: at(300) },
]

const deployHistory = [
  { changeId: "01JF000000000000000DEPLOY3", actor: "system:auto-deploy", from: hex(2, 40), to: hex(3, 40), result: "succeeded", at: at(60 * 20) },
  { changeId: "01JF000000000000000DEPLOY2", actor: "user:01JE000000000000000000U001", from: hex(1, 40), to: hex(2, 40), result: "failed", at: at(60 * 26) },
  { changeId: "01JF000000000000000DEPLOY1", actor: "user:01JE000000000000000000U002", from: "", to: hex(1, 40), result: "succeeded", at: at(60 * 24 * 14) },
]

// The public key that a create or a rotation answers (stacks.stack.create).
export const deployKey = { publicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIF8sJv2QkR1mXo4b7NcW3eTq9yLh6uZaD0pGf5rKs2Vt darkpanel-stack-shop" }

export const stackDetail = {
  ...stacksBehind[0]!,
  commits: commitsBehind,
  deploys: deployHistory,
  publicKey: deployKey.publicKey,
  hostKeyFingerprint: "SHA256:+DiY3wvvV6TuJJhbpZisF/zLDA0zPMSvHdkr4UvCOqU",
  envNames: ["DATABASE_URL", "SMTP_PASSWORD"],
  credentials: false,
}

// stackDetailWorst is a 40-character stack 50 commits behind, the most a read
// lists, each with a long subject.
export const stackDetailWorst = {
  ...stackDetail,
  ...stacksWorst[0]!,
  head: hex(700, 40),
  commits: Array.from({ length: 50 }, (_, i) => ({ hash: hex(700 + i, 40), subject: LONG(`Commit ${i} of the`, 120), author: LONG("Author", 60), date: at(30 * i) })),
  envNames: Array.from({ length: 12 }, (_, i) => `${"LONG_VARIABLE_NAME_".repeat(3)}${i}`),
}

// The refusal of an untrusted stack: one field error per key, whose message is
// the file. It never names a value.
export const restrictedRefusal = {
  code: "stacks.restricted",
  errors: [
    { path: "/services/agent/privileged", message: "compose.yaml" },
    { path: "/services/agent/volumes[0]", message: "compose.yaml" },
    { path: "/services/web/network_mode", message: "compose.override.yaml" },
    { path: "/services/web/cap_add", message: "compose.override.yaml" },
  ],
}

// ---- Image updates (docker.images.updates)

export interface M12ImageRef {
  ref: string
  registry: string
  status: "current" | "update_available" | "pinned" | "local" | "unknown"
  reason: "" | "needs registry sign-in" | "registry sign-in refused" | "registry sign-in lacks access" | "not found" | "rate limited" | "unreachable" | "Docker cannot read the image" | "Docker cannot read the container"
  localDigest: string
  registryDigest: string
  checkedAt: string
  retryAfter?: string
  due?: boolean
  containers: string[]
  projects: string[]
}

export interface M12ProjectUpdate {
  project: string
  owner: "docker" | "stacks" | "databases"
  target: string
  updateAvailable: boolean
  windowStart: string
  windowEnd: string
  windowOpen: boolean
  digest: string
  updateDue: boolean
  lastAttempt: { project: string; digest: string; changeId: string; result: string; code: string; at: string } | null
}

export interface M12ContainerUpdate {
  name: string
  ref: string
  project?: string
  status: "" | M12ImageRef["status"]
  update: boolean
  updatable: boolean
}

export interface M12ImageUpdates {
  checkedAt: string
  retryDue?: boolean
  refusedSignIns: string[]
  references: M12ImageRef[]
  projects: M12ProjectUpdate[]
  containers: M12ContainerUpdate[]
}

const NO_WINDOW = { windowStart: "", windowEnd: "" }
const digest = (seed: number) => `sha256:${hex(seed, 64)}`

// registryOf is the registry of a reference by Docker's rule: what stands
// before its first slash, when that looks like a host. An image ID has none.
const registryOf = (r: string) => (r.startsWith("sha256:") ? "" : (/^(localhost|[^/]*[.:][^/]*)\//.exec(r)?.[1] ?? "docker.io"))

function ref(r: string, status: M12ImageRef["status"], containers: string[], projects: string[], reason: M12ImageRef["reason"] = ""): M12ImageRef {
  const local = digest(r.length)
  const unread = reason.startsWith("Docker cannot read")
  return {
    ref: r,
    registry: registryOf(r),
    status,
    reason,
    localDigest: status === "local" || unread ? "" : local,
    registryDigest: status === "update_available" ? digest(r.length + 1) : status === "current" ? local : "",
    checkedAt: unread ? "" : at(40),
    ...(reason === "rate limited" ? { retryAfter: "2026-12-12T15:40:00Z" } : {}),
    containers,
    projects,
  }
}

export const imagesNeverChecked: M12ImageUpdates = { checkedAt: "", refusedSignIns: [], references: [], projects: [], containers: [] }

export const imagesCurrent: M12ImageUpdates = {
  checkedAt: at(40),
  refusedSignIns: [],
  references: [ref("nginx:1.27", "current", ["shop-web-1"], ["shop"]), ref("redis:7.4", "current", ["shop-redis-1"], ["shop"])],
  projects: [{ project: "shop", owner: "stacks", target: "shop", updateAvailable: false, ...NO_WINDOW, windowOpen: false, digest: "", updateDue: false, lastAttempt: null }],
  containers: [
    { name: "shop-redis-1", ref: "redis:7.4", project: "shop", status: "current", update: false, updatable: true },
    { name: "shop-web-1", ref: "nginx:1.27", project: "shop", status: "current", update: false, updatable: true },
  ],
}

// imagesEvery holds every status and every unknown reason.
export const imagesEvery: M12ImageUpdates = {
  checkedAt: at(40),
  refusedSignIns: ["registry.gitlab.com"],
  references: [
    ref("nginx:1.27", "update_available", ["shop-web-1"], ["shop"]),
    ref("postgres:17", "update_available", ["darkpanel-db-shop-db"], ["darkpanel-db-shop-db"]),
    ref("redis:7.4", "current", ["shop-redis-1"], ["shop"]),
    ref("grafana/grafana@sha256:" + hex(7, 64), "pinned", ["grafana"], []),
    ref("shop-worker:dev", "local", ["shop-worker-1"], ["shop"]),
    ref("ghcr.io/acme/private-api:2.3", "unknown", ["api-1"], ["api"], "needs registry sign-in"),
    ref("registry.gitlab.com/acme/payroll:4.1", "unknown", ["payroll-1"], [], "registry sign-in refused"),
    ref("quay.io/acme/reports:9", "unknown", ["reports-1"], [], "registry sign-in lacks access"),
    ref("acme/retired-image:1.0", "unknown", ["legacy-1"], [], "not found"),
    ref("prom/prometheus:v3.1", "unknown", ["monitoring-prometheus-1"], ["monitoring"], "rate limited"),
    ref("registry.internal.example:5000/tools:latest", "unknown", ["tools-1"], [], "unreachable"),
    ref("acme/mailer:3.2", "unknown", ["mailer-1"], [], "Docker cannot read the image"),
    // Which reference such a container was made from is not known.
    ref(digest(8), "unknown", ["cron-1"], [], "Docker cannot read the container"),
  ],
  projects: [
    { project: "api", owner: "docker", target: "api", updateAvailable: false, ...NO_WINDOW, windowOpen: false, digest: "", updateDue: false, lastAttempt: null },
    { project: "darkpanel-db-shop-db", owner: "databases", target: "shop-db", updateAvailable: true, ...NO_WINDOW, windowOpen: false, digest: digest(19), updateDue: false, lastAttempt: null },
    { project: "monitoring", owner: "stacks", target: "monitoring", updateAvailable: false, ...NO_WINDOW, windowOpen: false, digest: "", updateDue: false, lastAttempt: null },
    {
      project: "shop",
      owner: "stacks",
      target: "shop",
      updateAvailable: true,
      windowStart: "03:00",
      windowEnd: "05:00",
      windowOpen: true,
      digest: digest(11),
      updateDue: false,
      lastAttempt: { project: "shop", digest: digest(11), changeId: "01JF000000000000000UPDATE1", result: "failed", code: "docker.image_gone", at: at(20) },
    },
  ],
  containers: [
    { name: "api-1", ref: "ghcr.io/acme/private-api:2.3", project: "api", status: "unknown", update: false, updatable: true },
    { name: "cron-1", ref: digest(8), status: "unknown", update: false, updatable: false },
    { name: "darkpanel-db-shop-db", ref: "postgres:17", project: "darkpanel-db-shop-db", status: "update_available", update: true, updatable: true },
    { name: "grafana", ref: "grafana/grafana@sha256:" + hex(7, 64), status: "pinned", update: false, updatable: false },
    { name: "legacy-1", ref: "acme/retired-image:1.0", status: "unknown", update: false, updatable: false },
    { name: "mailer-1", ref: "acme/mailer:3.2", status: "unknown", update: false, updatable: false },
    { name: "monitoring-prometheus-1", ref: "prom/prometheus:v3.1", project: "monitoring", status: "unknown", update: false, updatable: true },
    { name: "payroll-1", ref: "registry.gitlab.com/acme/payroll:4.1", status: "unknown", update: false, updatable: false },
    { name: "reports-1", ref: "quay.io/acme/reports:9", status: "unknown", update: false, updatable: false },
    { name: "shop-redis-1", ref: "redis:7.4", project: "shop", status: "current", update: false, updatable: true },
    { name: "shop-web-1", ref: "nginx:1.27", project: "shop", status: "update_available", update: true, updatable: true },
    { name: "shop-worker-1", ref: "shop-worker:dev", project: "shop", status: "local", update: false, updatable: true },
    { name: "tools-1", ref: "registry.internal.example:5000/tools:latest", status: "unknown", update: false, updatable: false },
  ],
}

// A project's window (docker.project.autoupdate).
export const autoUpdateWindow = { project: "shop", start: "03:00", end: "05:00" }

// ---- Registry sign-ins (docker.registry.list, .login and .logout)

export interface M12SignIn {
  registry: string
  user: string
  setAt: string
  state: "accepted" | "unchecked" | "refused" | "unreadable"
  stateAt: string
}

const signIn = (registry: string, user: string, state: M12SignIn["state"], days: number): M12SignIn => ({ registry, user, setAt: at(60 * 24 * days), state, stateAt: at(40) })

// signInsDefault is what the host of imagesEvery and imagesRefused has stored, in
// every state. It has no sign-in to ghcr.io.
export const signInsDefault: M12SignIn[] = [
  signIn("docker.io", "acmebot", "accepted", 12),
  signIn("harbor.example.com", "robot$deploy", "unchecked", 3),
  signIn("quay.io", "acme+reports", "accepted", 30),
  signIn("registry.gitlab.com", "gitlab+deploy-token-17", "refused", 90),
  signIn("registry.internal.example:5000", "web-1", "unreadable", 200),
]

// signInsWorst is as many sign-ins as a host keeps, all refused, with the longest
// names: 253 characters for a registry, one label of it without a place to break,
// and 255 for a user.
export const signInsWorst: M12SignIn[] = Array.from({ length: 20 }, (_, i) =>
  signIn([LONG(`registry-${String(i).padStart(2, "0")}`, 63), "x".repeat(63), LONG("mirrors", 63), LONG("company", 57), "com"].join("."), LONG("robot", 255), "refused", 90),
)

const HOST = "01JE00000000000000000000H1"

const registryPlan = (action: string, confirmation: string | null, ...lines: string[]): Plan => ({
  planId: "01JF00000000000000000PLAN1",
  hostId: HOST,
  action,
  version: 1,
  inputHash: hex(31, 64),
  diff: lines.map((l) => ({ op: l.charAt(0), text: l.slice(2) })),
  guards: [],
  expiresAt: at(-10),
  confirmation,
})

const loginPlan = (first: string[], ...more: string[]) =>
  registryPlan(
    "docker.registry.login",
    null,
    ...first,
    "  every pull on this host uses it: images, Compose projects, Git stacks, databases, Darkpanel's own containers and update checks",
    "  whoever writes a stack or Compose file for this host, an untrusted Git stack included, can then run every image this account can read",
    "  the password is stored sealed, and readable by root in /var/lib/darkpanel/agent/docker-config/config.json",
    ...more,
  )

const { registry: LONG_REGISTRY, user: LONG_USER } = signInsWorst[0]!

// The plans of a sign-in and of a sign-out. The first sign-in of a host takes the
// place of what root wrote into Docker's configuration by hand.
export const registryPlans = {
  first: loginPlan([
    "- the entry for quay.io that was made by hand in config.json",
    "- the setting proxies that was made by hand in config.json",
    "+ the sign-in of acme-bot to ghcr.io, which ghcr.io just accepted",
  ]),
  replace: loginPlan(
    ["- the sign-in of old-bot to Docker Hub", "+ the sign-in of acmebot to Docker Hub, which Docker Hub just accepted"],
    "  Docker Hub counts the pulls and checks of all hosts with this account together",
  ),
  unchecked: loginPlan([
    "+ the sign-in of robot$deploy to harbor.example.com",
    "  harbor.example.com takes any password, so this one is not checked; a wrong one shows at the first pull",
  ]),
  silent: loginPlan([
    "+ the sign-in of web-1 to registry.internal.example:5000",
    "  registry.internal.example:5000 did not say whether it looks at passwords, so this one counts as not checked; a wrong one shows at the first pull",
  ]),
  worst: loginPlan([`- the sign-in of ${LONG_USER} to ${LONG_REGISTRY}`, `+ the sign-in of ${LONG_USER} to ${LONG_REGISTRY}, which ${LONG_REGISTRY} just accepted`]),
  signOut: registryPlan(
    "docker.registry.logout",
    "ghcr.io",
    "- the sign-in of acme-bot to ghcr.io",
    "  containers made from images of ghcr.io: shop-web-1, shop-worker-1",
    "  running containers keep running; private images of ghcr.io can then not be pulled, checked or updated",
    "  older copies of the agent's database keep the sealed password: revoke the token at ghcr.io to end its use",
  ),
}

export interface M12SignInRefusal {
  // What stood in the form's field Registry.
  typed: string
  code: string
  detail: string
  errors: { path: string; message: string }[]
}

const atFields = (code: string, typed: string, ...errors: M12SignInRefusal["errors"]): M12SignInRefusal => ({ typed, code, detail: errors.map((e) => e.message).join("; "), errors })
const atRegistry = (code: string, typed: string, message: string) => atFields(code, typed, { path: "/registry", message })
const unreachable = (typed: string, message: string) => atRegistry("docker.registry_unreachable", typed, message)

// What the plan of a sign-in is refused with.
export const signInRefusals = {
  password: atFields("docker.registry_refused", "ghcr.io", { path: "/password", message: "ghcr.io refused this user with this password or token. An account with two-factor sign-in needs a token." }),
  noAddress: unreachable("ghcr.oi", "no address was found for ghcr.oi; check the name"),
  noAnswer: unreachable("registry.internal.example:5000", "nothing answered at registry.internal.example:5000"),
  slow: unreachable("harbor.example.com", "harbor.example.com did not answer within 15 s"),
  proxy: unreachable("ghcr.io", "a proxy or firewall between this host and ghcr.io refused the request; check the proxy that Docker uses on this host"),
  busy: unreachable("harbor.example.com", "harbor.example.com answers with HTTP 503; try again later"),
  limited: unreachable("docker.io", "Docker Hub takes no more requests for now; try again later"),
  lockedOut: unreachable("docker.io", "Docker Hub has locked this user or this host's address out for some minutes after too many wrong sign-ins; try again later"),
  certificate: unreachable(
    "registry.internal.example:5000",
    "Docker does not trust the certificate of registry.internal.example:5000; put its CA certificate into /etc/docker/certs.d/registry.internal.example:5000/ca.crt on the host",
  ),
  certificateHub: unreachable(
    "docker.io",
    "Docker does not trust the certificate that it was shown for Docker Hub; if a proxy or firewall opens the connection, add its CA certificate to those of the host and restart Docker",
  ),
  plainHttp: unreachable("10.0.0.5:5000", "10.0.0.5:5000 answers without TLS, which Docker takes only from a registry that insecure-registries in /etc/docker/daemon.json names"),
  unknown: unreachable("harbor.example.com", "Docker could not ask harbor.example.com; the agent's log has its answer"),
  noRegistry: atRegistry("docker.registry_invalid", "www.example.com", "www.example.com answered, but not as a container registry (HTTP 404)"),
  odd: atRegistry("docker.registry_invalid", "harbor.example.com", "harbor.example.com answered the sign-in with HTTP 400; check the name, the user and the password"),
  full: atRegistry("request.invalid_input", "ghcr.io", "this host holds 20 sign-ins, the most it keeps; remove one first"),
  web: atRegistry("request.invalid_input", "github.com", "GitHub's registry is ghcr.io"),
  noHost: atRegistry("request.invalid_input", "registry", "a registry's name has a dot or a port, such as registry.example.com"),
  misspelt: atRegistry("request.invalid_input", "ghcr..io", "a registry's name is a host with an optional port, such as registry.example.com:5000"),
  // Each field that is wrong has its own message.
  fields: atFields(
    "request.invalid_input",
    "ghcr.io/acme",
    { path: "/registry", message: "name the registry without a path, such as ghcr.io" },
    { path: "/user", message: "a user name holds no colon" },
    { path: "/password", message: "a password is one line; for a Google key use the user _json_key_base64" },
  ),
  // No field is wrong: something of somebody else's stands in the way on the host.
  directory: {
    typed: "ghcr.io",
    code: "docker.compose_unavailable",
    detail: "/var/lib/darkpanel/agent/docker-config exists and is not Darkpanel's; move it away",
    errors: [],
  } as M12SignInRefusal,
  worst: unreachable(LONG_REGISTRY, `Docker does not trust the certificate of ${LONG_REGISTRY}; put its CA certificate into /etc/docker/certs.d/${LONG_REGISTRY}/ca.crt on the host`),
}

const refusedDeploy = (step: string): Change => ({
  id: "01JF000000000000000DEPLOY4",
  hostId: HOST,
  action: "stacks.stack.deploy",
  version: 1,
  class: "compensable",
  state: "failed",
  actor: "user:01JE000000000000000000U002",
  createdAt: at(6),
  updatedAt: at(5),
  revertDeadline: null,
  output: null,
  error: { code: "docker.registry_refused", message: `ghcr.io refused the image of service web in project shop: it asks for a sign-in, or has no such image; ${step}` },
  compensatedBy: null,
  parentChangeId: null,
  owner: null,
  repairedBy: null,
  repairOutcome: null,
  override: null,
})

// The deploy of a stack whose image its registry keeps back.
export const refusedDeploys = {
  default: refusedDeploy("an admin can sign in under Registries on the host's Docker tab"),
  // Nobody can change the host's sign-ins while its Docker module is off.
  moduleOff: refusedDeploy("turn the docker module on to change its sign-ins"),
}

// stacksOf is what the updates tell of a host that runs Git stacks alone.
const stacksOf = (references: M12ImageRef[]): M12ImageUpdates => ({
  checkedAt: at(40),
  refusedSignIns: [...new Set(references.filter((r) => r.reason === "registry sign-in refused").map((r) => r.registry))],
  references,
  projects: [...new Set(references.flatMap((r) => r.projects))]
    .sort()
    .map((name) => ({ project: name, owner: "stacks", target: name, updateAvailable: false, ...NO_WINDOW, windowOpen: false, digest: "", updateDue: false, lastAttempt: null })),
  containers: references
    .flatMap((r) => r.containers.map((name): M12ContainerUpdate => ({ name, ref: r.ref, project: r.projects[0]!, status: r.status, update: false, updatable: true })))
    .sort((a, b) => (a.name < b.name ? -1 : 1)),
})

// imagesRefused has an image that its registry kept back for each reason, a project
// with the images of two such registries, and a public image of one of them.
export const imagesRefused = stacksOf([
  ref("acme/billing:2.1", "unknown", ["billing-web-1"], ["billing"], "registry sign-in lacks access"),
  ref("ghcr.io/acme/shop-web:3.2", "unknown", ["shop-web-1"], ["shop"], "needs registry sign-in"),
  ref("ghcr.io/acme/shop-worker:3.2", "unknown", ["shop-worker-1"], ["shop"], "needs registry sign-in"),
  ref("ghcr.io/acme/status:1.4", "current", ["shop-status-1"], ["shop"]),
  ref("prom/prometheus:v3.1", "unknown", ["monitoring-prometheus-1"], ["monitoring"], "rate limited"),
  ref("redis:7.4", "current", ["shop-redis-1"], ["shop"]),
  ref("registry.gitlab.com/acme/payments:4.1", "unknown", ["shop-payments-1"], ["shop"], "registry sign-in refused"),
])

// imagesLookAlike has an image whose registry only looks like GitHub's.
export const imagesLookAlike = stacksOf([ref("ghcr.io.packages-cdn.example/acme/shop-web:3.2", "unknown", ["shop-web-1"], ["shop"], "needs registry sign-in")])

// imagesAskedAgain is the host of imagesRefused right after its sign-in to ghcr.io, before the
// check that this makes due.
export const imagesAskedAgain: M12ImageUpdates = {
  ...imagesRefused,
  retryDue: true,
  references: imagesRefused.references.map((r) => (r.registry === "ghcr.io" ? { ...r, retryAfter: at(0), due: true } : r)),
}

// imagesRefusedWorst is 200 containers in 20 projects, each with the images of a
// registry with the longest name.
export const imagesRefusedWorst = stacksOf(
  signInsWorst.map(({ registry }, i) =>
    ref(
      `${registry}/a:${LONG("v1", 128)}`,
      "unknown",
      Array.from({ length: 10 }, (_, n) => LONG(`container-${String(20 * n + i).padStart(3, "0")}`, 60)),
      [LONG(`stack-${String(i).padStart(2, "0")}`, 40)],
      (["needs registry sign-in", "registry sign-in refused", "registry sign-in lacks access"] as const)[i % 3],
    ),
  ),
)
