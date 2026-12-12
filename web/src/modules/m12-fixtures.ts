// The M12 fixture data: what the backups, databases, stacks and image update
// reads answer, in their API shapes, for the state boards, the unit tests and
// the e2e mock API. Each worst case holds what spec UX-10 asks a page to hold:
// 200 plans, 500 snapshots, 50 commits behind and 60-character names (40 for
// plan slugs and stack names, whose patterns stop there).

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
  createdAt: string
  s3?: { endpoint: string; bucket: string; prefix: string; region: string; accessKeyId: string; secretKeyStored: boolean } | null
  b2?: { bucket: string; prefix: string; region: string; keyId: string; applicationKeyStored: boolean } | null
  sftp?: { host: string; port: number; user: string; basePath: string; knownHosts: string; publicKey: string } | null
}

export const sftpPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIM2kq7vXg4yJm0cS9fQbWZ1n3pR8tL6uH5dE2aYxKc0B darkpanel-backups"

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
    sftp: { host: "u12345.your-storagebox.de", port: 23, user: "u12345", basePath: "/backups", knownHosts: "", publicKey: sftpPublicKey },
  },
]

// Destination test results (backups.destination.test), in words (UX-2).
export const destinationTests = [
  { result: "reachable", status: "ok", text: "Reachable: web-1 wrote and read back a test file" },
  { result: "unauthorised", status: "error", text: "Unauthorised: the server refused the credentials from web-1" },
  { result: "host_key_mismatch", status: "error", text: "Host key mismatch: the server's key is not the one stored" },
  { result: "unreachable", status: "warn", text: "Unreachable: web-1 could not connect within 30 seconds" },
] as const

// ---- Repositories (backups.repo.list)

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

export const recoveryKit = {
  location: "s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel/web-1",
  password: "tide-ochre-lantern-48-frost-velvet-quarry-91",
}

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
      { id: "c02e9f17", kind: "volume", source: "shop_uploads", files: 9_904, bytesAdded: 21_500_000, state: "succeeded" },
    ],
    nextDue: "2026-12-13T02:34:00Z",
  },
]

// ---- Snapshots (backups.snapshot.list, backups.snapshot.ls)

export interface M12Snapshot {
  id: string
  time: string
  plan?: string
  kind: "files" | "volume" | "db"
  source: string
  size: number
  preRestoreOf?: string
}

export const snapshotsDefault: M12Snapshot[] = [
  { id: "a81d33e0f2c4", time: at(60 * 7), plan: "nightly-files", kind: "files", source: "/etc, /srv/www", size: 4_210_000_000 },
  { id: "c02e9f17b8a1", time: at(60 * 7), plan: "nightly-files", kind: "volume", source: "shop_uploads", size: 1_380_000_000 },
  { id: "4f9c2a1b7d55", time: at(60 * 6), plan: "databases", kind: "db", source: "shop-db/shop", size: 48_200_000 },
  { id: "9e7b1c04aa3f", time: at(60 * 30), kind: "files", source: "/srv/www", size: 3_990_000_000, preRestoreOf: "nightly-files" },
]

const KINDS = ["files", "volume", "db"] as const
// snapshotsWorst is one page of 500 snapshots with 60-character sources.
export const snapshotsWorst: M12Snapshot[] = Array.from({ length: 500 }, (_, i) => {
  const kind = KINDS[i % 3]!
  return {
    id: hex(i + 1, 12),
    time: at(60 * i),
    plan: LONG(`plan-${String(i % 200).padStart(3, "0")}`, 40),
    kind,
    source: kind === "db" ? `shop-db/${LONG(`tenant_${i}`, 51)}` : LONG(kind === "files" ? `/srv/tenant-${i}` : `volume-${i}`, 60),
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

export const restoreCopyResult = { path: "/var/lib/darkpanel-data/restores/01JF0000000000000000RESTOR", size: 312_000_000 }
export const restoreInplaceResult = { preRestore: "9e7b1c04aa3f", paths: ["/srv/www/shop/config"] }
export const restoreNoSpace = { code: "backups.no_space", detail: "The restore needs 4.2 GB; /var/lib/darkpanel-data has 1.1 GB free" }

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

export const instancesDefault: { instances: M12Instance[]; keptVolumes: M12KeptVolume[] } = {
  instances: [
    { name: "shop-db", engine: "postgres", major: "17", image: "postgres:17-alpine", version: "17.2", state: "running", health: "healthy", dataBytes: 812_000_000, loopbackPort: 15432, lastDump: at(60 * 6), update: { autoUpdateStart: "03:00", autoUpdateEnd: "05:00" }, createdAt: at(60 * 24 * 20) },
    { name: "analytics", engine: "mysql", major: "8.4", image: "mysql:8.4", version: "8.4.3", state: "running", health: "healthy", dataBytes: 2_340_000_000, lastDump: "", update: OFF, createdAt: at(60 * 24 * 9) },
  ],
  keptVolumes: [{ name: "darkpanel-db-legacy-data", instance: "legacy", createdAt: at(60 * 24 * 60) }],
}

export const instancesUnhealthy: M12Instance[] = [
  { ...instancesDefault.instances[0]!, health: "unhealthy" },
  { ...instancesDefault.instances[1]!, state: "exited", health: "", dataBytes: null, dataBytesNote: "The instance is not running" },
]

export const instanceDetail = {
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

export const passwordOnce = {
  user: "shop",
  password: "Qm7vT2xLp9cR4wZ8nB3kH6yF",
  connection: "postgresql://shop:Qm7vT2xLp9cR4wZ8nB3kH6yF@darkpanel-db-shop-db:5432/shop",
}

// ---- Stacks (stacks.stack.list, stacks.stack.get)

export interface M12AutoAttempt {
  commit: string
  result: "succeeded" | "failed" | "refused"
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
  auth: "none" | "ssh" | "https"
  pollMinutes: number
  healthWaitMinutes: number
  autoDeploy: boolean
  trusted: boolean
  hostKey: string
  createdAt: string
  deployed: string
  deployedAt: string
  behind: number | null
  running: number | null
  containers: number | null
  fetchedAt: string
  fetchResult: "" | "ok" | "auth_failed" | "host_key_mismatch" | "timeout" | "unreachable"
  auto: M12AutoAttempt | null
}

function stack(over: Partial<M12Stack> & Pick<M12Stack, "name" | "repository">): M12Stack {
  return {
    branch: "main",
    subdirectory: "",
    composeFiles: ["compose.yaml"],
    profiles: [],
    auth: "ssh",
    pollMinutes: 5,
    healthWaitMinutes: 2,
    autoDeploy: false,
    trusted: false,
    hostKey: "pinned",
    createdAt: at(60 * 24 * 14),
    deployed: hex(3, 40),
    deployedAt: at(60 * 20),
    behind: 0,
    running: 3,
    containers: 3,
    fetchedAt: at(3),
    fetchResult: "ok",
    auto: null,
    ...over,
  }
}

export const stacksDefault: M12Stack[] = [
  stack({ name: "shop", repository: "git@github.com:acme/shop-deploy.git", autoDeploy: true }),
  stack({ name: "monitoring", repository: "https://gitlab.com/acme/monitoring.git", auth: "https", behind: 3, running: 4, containers: 4 }),
  stack({ name: "traefik", repository: "git@github.com:acme/edge.git", trusted: true, hostKey: "first use", running: 1, containers: 1 }),
]

export const stacksBehind: M12Stack[] = [
  stack({
    name: "shop",
    repository: "git@github.com:acme/shop-deploy.git",
    autoDeploy: true,
    behind: 4,
    auto: { commit: hex(9, 40), result: "refused", code: "stacks.restricted", changeId: "", at: at(4) },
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

export const commitsBehind = [
  { hash: hex(21, 40), subject: "Raise the worker count to 4", author: "Mira Lind", at: at(30) },
  { hash: hex(22, 40), subject: "Pin redis to 7.4.1", author: "Mira Lind", at: at(55) },
  { hash: hex(23, 40), subject: "Add the healthcheck to the api service", author: "Jon Ortega", at: at(140) },
  { hash: hex(24, 40), subject: "Move uploads to the data directory", author: "Jon Ortega", at: at(300) },
]

export const deployHistory = [
  { changeId: "01JF000000000000000DEPLOY3", actor: "system:auto-deploy", from: hex(2, 40), to: hex(3, 40), result: "succeeded", at: at(60 * 20) },
  { changeId: "01JF000000000000000DEPLOY2", actor: "mira@acme.example", from: hex(1, 40), to: hex(2, 40), result: "failed", at: at(60 * 26) },
  { changeId: "01JF000000000000000DEPLOY1", actor: "mira@acme.example", from: "", to: hex(1, 40), result: "succeeded", at: at(60 * 24 * 14) },
] as const

export const restrictedRefusal = [
  { file: "compose.yaml", service: "agent", key: "privileged" },
  { file: "compose.yaml", service: "agent", key: "volumes: /var/run/docker.sock" },
  { file: "compose.override.yaml", service: "web", key: "network_mode: host" },
  { file: "compose.override.yaml", service: "web", key: "cap_add: SYS_ADMIN" },
]

export const deployKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIF8sJv2QkR1mXo4b7NcW3eTq9yLh6uZaD0pGf5rKs2Vt darkpanel-stack-shop"

// ---- Image updates (docker.images.updates)

export interface M12ImageRef {
  ref: string
  status: "current" | "update_available" | "pinned" | "local" | "unknown"
  reason: "" | "needs registry sign-in" | "not found" | "rate limited" | "unreachable"
  localDigest: string
  registryDigest: string
  checkedAt: string
  retryAfter?: string
  containers: string[]
  projects: string[]
}

export interface M12ProjectUpdate {
  project: string
  owner: "docker" | "stacks" | "databases"
  target: string
  updateAvailable: boolean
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
  references: M12ImageRef[]
  projects: M12ProjectUpdate[]
  containers: M12ContainerUpdate[]
}

const digest = (seed: number) => `sha256:${hex(seed, 64)}`

function ref(r: string, status: M12ImageRef["status"], containers: string[], projects: string[], reason: M12ImageRef["reason"] = ""): M12ImageRef {
  const local = digest(r.length)
  return {
    ref: r,
    status,
    reason,
    localDigest: status === "local" ? "" : local,
    registryDigest: status === "update_available" ? digest(r.length + 1) : status === "current" ? local : "",
    checkedAt: at(40),
    ...(reason === "rate limited" ? { retryAfter: "2026-12-12T15:40:00Z" } : {}),
    containers,
    projects,
  }
}

export const imagesNeverChecked: M12ImageUpdates = { checkedAt: "", references: [], projects: [], containers: [] }

export const imagesCurrent: M12ImageUpdates = {
  checkedAt: at(40),
  references: [ref("nginx:1.27", "current", ["shop-web-1"], ["shop"]), ref("redis:7.4", "current", ["shop-redis-1"], ["shop"])],
  projects: [{ project: "shop", owner: "stacks", target: "shop", updateAvailable: false, windowOpen: false, digest: "", updateDue: false, lastAttempt: null }],
  containers: [
    { name: "shop-redis-1", ref: "redis:7.4", project: "shop", status: "current", update: false, updatable: true },
    { name: "shop-web-1", ref: "nginx:1.27", project: "shop", status: "current", update: false, updatable: true },
  ],
}

// imagesEvery holds every status and every unknown reason.
export const imagesEvery: M12ImageUpdates = {
  checkedAt: at(40),
  references: [
    ref("nginx:1.27", "update_available", ["shop-web-1"], ["shop"]),
    ref("postgres:17-alpine", "update_available", ["darkpanel-db-shop-db"], ["darkpanel-db-shop-db"]),
    ref("redis:7.4", "current", ["shop-redis-1"], ["shop"]),
    ref("grafana/grafana@sha256:" + hex(7, 64), "pinned", ["grafana"], []),
    ref("shop-worker:dev", "local", ["shop-worker-1"], ["shop"]),
    ref("ghcr.io/acme/private-api:2.3", "unknown", ["api-1"], ["api"], "needs registry sign-in"),
    ref("acme/retired-image:1.0", "unknown", ["legacy-1"], [], "not found"),
    ref("prom/prometheus:v3.1", "unknown", ["monitoring-prometheus-1"], ["monitoring"], "rate limited"),
    ref("registry.internal.example:5000/tools:latest", "unknown", ["tools-1"], [], "unreachable"),
  ],
  projects: [
    { project: "api", owner: "docker", target: "api", updateAvailable: false, windowOpen: false, digest: "", updateDue: false, lastAttempt: null },
    { project: "darkpanel-db-shop-db", owner: "databases", target: "shop-db", updateAvailable: true, windowOpen: false, digest: digest(19), updateDue: false, lastAttempt: null },
    { project: "monitoring", owner: "stacks", target: "monitoring", updateAvailable: false, windowOpen: false, digest: "", updateDue: false, lastAttempt: null },
    {
      project: "shop",
      owner: "stacks",
      target: "shop",
      updateAvailable: true,
      windowOpen: true,
      digest: digest(11),
      updateDue: false,
      lastAttempt: { project: "shop", digest: digest(11), changeId: "01JF000000000000000UPDATE1", result: "failed", code: "docker.image_gone", at: at(20) },
    },
  ],
  containers: [
    { name: "api-1", ref: "ghcr.io/acme/private-api:2.3", project: "api", status: "unknown", update: false, updatable: true },
    { name: "darkpanel-db-shop-db", ref: "postgres:17-alpine", project: "darkpanel-db-shop-db", status: "update_available", update: true, updatable: true },
    { name: "grafana", ref: "grafana/grafana@sha256:" + hex(7, 64), status: "pinned", update: false, updatable: false },
    { name: "legacy-1", ref: "acme/retired-image:1.0", status: "unknown", update: false, updatable: false },
    { name: "monitoring-prometheus-1", ref: "prom/prometheus:v3.1", project: "monitoring", status: "unknown", update: false, updatable: true },
    { name: "shop-redis-1", ref: "redis:7.4", project: "shop", status: "current", update: false, updatable: true },
    { name: "shop-web-1", ref: "nginx:1.27", project: "shop", status: "update_available", update: true, updatable: true },
    { name: "shop-worker-1", ref: "shop-worker:dev", project: "shop", status: "local", update: false, updatable: true },
    { name: "tools-1", ref: "registry.internal.example:5000/tools:latest", status: "unknown", update: false, updatable: false },
  ],
}

export const autoUpdateWindow = { project: "shop", start: "03:00", end: "05:00" }
