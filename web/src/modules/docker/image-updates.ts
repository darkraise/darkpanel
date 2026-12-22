import type { Status } from "@/components/visual/status"
import type { Review } from "@/lib/reviews"
import type { DockerContainer, DockerProject } from "./types"

export type ImageStatus = "" | "current" | "update_available" | "pinned" | "local" | "unknown"

export interface ImageReference {
  ref: string
  status: ImageStatus
  // Why the status is unknown, in words.
  reason?: string
  registryDigest?: string
  retryAfter?: string
  projects: string[]
}

export interface UpdateAttempt {
  // Empty for a refused plan, which made no change.
  changeId: string
  result: string
  code: string
  at: string
}

export interface ProjectUpdate {
  project: string
  // The module whose action updates the project, and what that action names.
  owner: "docker" | "stacks" | "databases"
  target: string
  updateAvailable: boolean
  // The daily window of automatic updates, both empty when off.
  windowStart: string
  windowEnd: string
  windowOpen: boolean
  lastAttempt: UpdateAttempt | null
}

export interface ContainerUpdate {
  name: string
  // Empty when the container names its image by ID only.
  ref: string
  project?: string
  status: ImageStatus
  update: boolean
  // Whether an update of the project recreates the container.
  updatable: boolean
}

// ImageUpdates is what docker.images.updates and docker.images.check answer.
export interface ImageUpdates {
  checkedAt: string // empty before the first check
  references: ImageReference[]
  projects: ProjectUpdate[]
  containers: ContainerUpdate[]
}

// ImageState is an image's status as a list shows it.
export interface ImageState {
  image: ImageStatus
  status: Status
  label: string
  retryAfter?: string
}

const WORDS: Record<ImageStatus, [Status, string]> = {
  current: ["ok", "Current"],
  update_available: ["info", "Update available"],
  pinned: ["off", "Pinned"],
  local: ["off", "Built locally"],
  unknown: ["warn", "Unknown"],
  "": ["off", "Not checked"],
}

function stateOf(image: ImageStatus, of?: ImageReference): ImageState {
  const [status, label] = WORDS[image]
  if (image !== "unknown" || of?.reason === undefined || of.reason === "") return { image, status, label }
  return { image, status, label: `${label}: ${of.reason}`, retryAfter: of.retryAfter }
}

// containerState is how the image of the container called name stands. One
// made from an image ID follows no tag.
export function containerState(updates: ImageUpdates, name: string): ImageState {
  const c = updates.containers.find((u) => u.name === name)
  if (c === undefined) return stateOf("")
  return stateOf(c.ref === "" ? "pinned" : c.status, updates.references.find((r) => r.ref === c.ref))
}

// projectStates are what there is to say of a project's images: an update,
// and each reason why the state of one is unknown. Empty when all are known
// and none has an update.
export function projectStates(updates: ImageUpdates, name: string): ImageState[] {
  const refs = updates.references.filter((r) => r.projects.includes(name))
  if (refs.length === 0) return [stateOf("")]
  const states = refs.filter((r) => r.status === "unknown").map((r) => stateOf("unknown", r))
  if (projectUpdate(updates, name)?.updateAvailable === true) states.unshift(stateOf("update_available"))
  return states.filter((s, i) => states.findIndex((o) => o.label === s.label) === i)
}

export const projectUpdate = (updates: ImageUpdates, name: string) => updates.projects.find((p) => p.project === name)

// The states a list can be narrowed to.
export const FILTERS = { all: "All", update_available: "Update available", unknown: "Unknown" } as const
export type Filter = keyof typeof FILTERS

export const matches = (filter: Filter, states: ImageState[]) => filter === "all" || states.some((s) => s.image === filter)

const count = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`

// checkSummary says what a check found.
export function checkSummary({ references }: ImageUpdates): string {
  const having = (status: ImageStatus) => references.filter((r) => r.status === status).length
  const updates = having("update_available")
  const unknown = having("unknown")
  const found = updates === 0 ? "No updates available" : count(updates, "image has an update", "images have an update")
  return unknown === 0 ? found : `${found}, ${unknown} unknown`
}

// OWNERS are the modules that manage a Compose project of their own, by the
// tab of the host that does.
export const OWNERS = {
  stacks: { thing: "stack", tab: "Stacks" },
  databases: { thing: "database", tab: "Databases" },
} as const

const DATABASE_PROJECT = "darkpanel-db-"
const STACKS_TREE = "/var/lib/darkpanel-data/stacks/"

// projectOwner is whose a project is by the agent's own rule: a database's by
// its name, a stack's by its folder. It stands in for the updates, which say the
// same, while they load or cannot be read.
export function projectOwner({ name, directory }: Pick<DockerProject, "name" | "directory">): Pick<ProjectUpdate, "owner" | "target"> {
  if (name.startsWith(DATABASE_PROJECT)) return { owner: "databases", target: name.slice(DATABASE_PROJECT.length) }
  return { owner: directory.startsWith(STACKS_TREE) ? "stacks" : "docker", target: name }
}

// updatable says whether an action updates the project: names that start with
// darkpanel are the agent's own.
export const updatable = ({ owner, project }: Pick<ProjectUpdate, "owner" | "project">) => owner !== "docker" || !project.startsWith("darkpanel")

const UPDATE_ACTIONS = {
  docker: ["docker.compose.update", "project"],
  stacks: ["stacks.stack.update", "name"],
  databases: ["databases.instance.update", "name"],
} as const

export function updateOf({ project, owner, target }: ProjectUpdate): Review {
  const [action, key] = UPDATE_ACTIONS[owner]
  return {
    action,
    title: `Update project ${project}`,
    input: { [key]: target },
    done: `${project} updated`,
    doing: "Updating: pulls the images, then waits for the containers",
  }
}

export interface NewImage {
  service: string
  ref: string
  // The start of the registry's digest.
  digest: string
}

// newImages are the services of a project that its update gives another image,
// however many containers each runs. The updates name containers only, so
// containers says of which service each is; one it lacks stands by its own name.
export function newImages(updates: ImageUpdates, project: string, containers: Pick<DockerContainer, "name" | "service">[]): NewImage[] {
  const digest = (ref: string) => (updates.references.find((r) => r.ref === ref)?.registryDigest ?? "").replace(/^sha256:/, "").slice(0, 12)
  const images = updates.containers
    .filter((c) => c.project === project && c.update && c.updatable)
    .map((c) => ({ service: containers.find((d) => d.name === c.name)?.service ?? c.name, ref: c.ref, digest: digest(c.ref) }))
  return images.filter((i, n) => images.findIndex((o) => o.service === i.service && o.ref === i.ref) === n)
}

const ATTEMPTS: Record<string, [Status, string]> = {
  started: ["info", "Last attempt started"],
  succeeded: ["ok", "Last attempt succeeded"],
  failed: ["error", "Last attempt failed"],
  refused: ["warn", "Last attempt refused"],
}

export const attemptWords = (result: string): [Status, string] => ATTEMPTS[result] ?? ["off", `Last attempt: ${result}`]
