import { request } from "@/api/client"
import type { ComposeIssue } from "@/api/types"
import type { Status } from "@/components/visual/status"
import type { Review as AnyReview } from "@/lib/reviews"

// The reads of the databases module as the page uses them. Times are RFC 3339,
// "" when there is none.

export interface Instance {
  name: string
  engine: string
  major: string
  version: string
  state: string
  health: string
  dataBytes: number | null
  dataBytesNote?: string
  loopbackPort?: number
  lastDump: string
  update: { autoUpdateStart: string; autoUpdateEnd: string }
}

export interface KeptVolume {
  name: string
  instance: string
}

export interface InstanceList {
  instances: Instance[]
  keptVolumes: KeptVolume[]
  offered: { engine: string; major: string }[]
  composeIssue?: ComposeIssue
}

export type Access = "owner" | "read-only"

export interface InstanceDetail {
  databases: { name: string; bytes: number }[]
  users: {
    name: string
    // Only of a user that is no ordinary one.
    role?: "superuser" | "temporary"
    grants: { database: string; access: Access }[]
  }[]
}

// NewSecret is the output of the changes that make a password.
export interface NewSecret {
  password: string
  connectionString?: string
}

export interface SuperuserSecret {
  user: string
  password: string
}

export interface Review extends AnyReview {
  // The user whose password the change makes; it is shown once.
  passwordOf?: { instance: string; user: string }
}

// startNeedsCompose tells whether Compose makes the container again: a start of
// one that is there goes through Docker alone.
export const startNeedsCompose = (i: Instance) => i.state === "missing"

// removeNeedsCompose tells whether Compose has a container to take down.
export const removeNeedsCompose = (i: Instance) => i.state !== "missing"

export const databasesKey = (hostId: string, ...rest: string[]) => ["resource", hostId, "databases", ...rest] as const

interface Engine {
  label: string
  port: number
  userChars: number
}

export const ENGINES: Record<string, Engine> = {
  postgres: { label: "PostgreSQL", port: 5432, userChars: 63 },
  mysql: { label: "MySQL", port: 3306, userChars: 32 },
}

export const engineLabel = (engine: string) => ENGINES[engine]?.label ?? engine

export const engineText = (i: Instance) => `${engineLabel(i.engine)} ${i.version === "" ? i.major : i.version}`

// isUp says whether the instance's container runs, as Docker counts it.
export const isUp = (i: Instance) => i.state === "running" || i.state === "restarting" || i.state === "paused"

const capital = (word: string) => word.charAt(0).toUpperCase() + word.slice(1)

export function stateStatus(i: Instance): [Status, string] {
  if (i.state === "running") return ["ok", "Running"]
  if (i.state === "missing") return ["error", "No container"]
  if (i.state === "restarting") return ["warn", "Restarting"]
  return ["off", capital(i.state)]
}

const HEALTH_STATUS: Record<string, Status> = { healthy: "ok", starting: "info", unhealthy: "error" }

export function healthStatus(i: Instance): [Status, string] | null {
  const status = HEALTH_STATUS[i.health]
  return status === undefined ? null : [status, capital(i.health)]
}

// instancesStatus is how the instances of a host stand together.
export function instancesStatus(instances: Instance[]): { status: Status; label: string } | undefined {
  if (instances.length === 0) return undefined
  const running = instances.filter((i) => i.state === "running").length
  if (running < instances.length) return { status: "warn", label: `${running} of ${instances.length} running` }
  const unhealthy = instances.filter((i) => i.health === "unhealthy").length
  return unhealthy > 0 ? { status: "warn", label: `${unhealthy} unhealthy` } : { status: "ok", label: "Running" }
}

export function stateText(i: Instance): string {
  if (i.state === "missing") return "no container"
  if (!isUp(i)) return "stopped"
  return i.health === "" ? i.state : `${i.state} and ${i.health}`
}

// inContainers is the address other containers reach the instance at.
export const inContainers = (i: Instance) => `darkpanel-db-${i.name}:${ENGINES[i.engine]?.port ?? ""}`

export const onHost = (i: Instance) => (i.loopbackPort === undefined ? null : `127.0.0.1:${i.loopbackPort}`)

// What a user is that is no ordinary one. A restore that could not remove its
// own user leaves it to the next one.
export const ROLE_STATUS: Record<string, [Status, string]> = {
  superuser: ["warn", "Superuser"],
  temporary: ["info", "Temporary, made by a restore"],
}

const INSTANCE_CHARS = 31
const IDENT_CHARS = 63

// manageable says whether the module's actions take a database's or a user's
// name; one made by hand can have any.
export const manageable = (name: string) => identProblem(name) === undefined

// identProblem is why name cannot be a database's or, with its engine's
// userChars, a user's.
export function identProblem(name: string, chars = IDENT_CHARS): string | undefined {
  if (name === "") return "Enter a name"
  if (!/^[a-z0-9_]+$/.test(name)) return "Use lower case letters, digits and underscores"
  if (/^\d/.test(name)) return "Start with a letter or an underscore"
  return name.length > chars ? `Use at most ${chars} characters` : undefined
}

export function instanceNameProblem(name: string, list: InstanceList): string | undefined {
  if (name === "") return "Enter a name"
  if (!/^[a-z0-9-]+$/.test(name)) return "Use lower case letters, digits and hyphens"
  if (name.startsWith("-")) return "Start with a letter or a digit"
  if (name.length > INSTANCE_CHARS) return `Use at most ${INSTANCE_CHARS} characters`
  if (list.instances.some((i) => i.name === name)) return `${name} already exists`
  if (list.keptVolumes.some((v) => v.instance === name)) return `A kept data volume blocks ${name}; delete it first`
  return undefined
}

// revealSuperuser asks the host for an instance's superuser password. The API
// client asks for an authenticator code first when the session needs one.
export async function revealSuperuser(hostId: string, name: string): Promise<SuperuserSecret> {
  const answer = await request<{ value: SuperuserSecret }>(
    "POST",
    `/api/v1/hosts/${encodeURIComponent(hostId)}/actions/databases.superuser.reveal/v1/reveal`,
    { input: { name } },
  )
  return answer.value
}
