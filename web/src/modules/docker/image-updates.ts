import type { Status } from "@/components/visual/status"
import { formatClock } from "@/lib/format"
import type { Review } from "@/lib/reviews"
import { normalizeRegistry, registryName } from "./registry-name"
import type { DockerContainer, DockerProject } from "./types"

export type ImageStatus = "" | "current" | "update_available" | "pinned" | "local" | "unknown"

export interface ImageReference {
  ref: string
  // docker.io for Docker Hub, empty for an image ID.
  registry: string
  status: ImageStatus
  // Why the status is unknown, in words.
  reason?: string
  registryDigest?: string
  // When it is asked about again ahead of the daily check, and whether that time has
  // come by the host's clock, from which the browser's may differ.
  retryAfter?: string
  due?: boolean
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
  // Whether that time has come for one of the references, which the controller then checks.
  retryDue?: boolean
  // The registries that no longer accept the sign-in stored for them.
  refusedSignIns: string[]
  references: ImageReference[]
  projects: ProjectUpdate[]
  containers: ContainerUpdate[]
}

// Offer is the sign-in that may bring back an image which its registry keeps back.
export interface Offer {
  registry: string
  // What its button says.
  words: string
  // Whether it takes the place of the one that is stored.
  replace: boolean
  // Why the image asks for it.
  why: string
}

// ImageState is an image's status as a list shows it.
export interface ImageState {
  image: ImageStatus
  status: Status
  label: string
  // When its registry is asked about it again.
  again?: string
  offer?: Offer
  // Whether the offer is a guess that stands behind a tip: nothing says that a sign-in helps.
  perhaps?: boolean
  // What else the label may mean, or what helps where no sign-in does.
  or?: string
}

const WORDS: Record<ImageStatus, [Status, string]> = {
  current: ["ok", "Current"],
  update_available: ["info", "Update available"],
  pinned: ["off", "Pinned"],
  local: ["off", "Built locally"],
  unknown: ["warn", "Unknown"],
  "": ["off", "Not checked"],
}

const NEEDS_SIGN_IN = "needs registry sign-in"
const LACKS_ACCESS = "registry sign-in lacks access"

// offerOf is what helps when a registry keeps an image back. It answers the same for an
// image that it does not have, so nothing of it is certain. chosenBy is who wrote the
// image's name and with it chose where a password goes, or what a token has to read.
function offerOf({ ref, registry, reason }: ImageReference, chosenBy?: string): Offer | undefined {
  const name = registryName(registry)
  const image = ref.startsWith(`${registry}/`) ? ref.slice(registry.length + 1) : ref
  const chosen = chosenBy === undefined ? "" : ` ${chosenBy} chose this image and its registry.`
  switch (reason) {
    case NEEDS_SIGN_IN:
      return { registry, words: `Sign in to ${name}`, replace: false, why: `${name} gives ${image} only to a signed-in account, or has no such image.${chosen}` }
    case "registry sign-in refused":
      return { registry, words: `Sign in again to ${name}`, replace: true, why: `${name} no longer accepts the stored sign-in.` }
    case LACKS_ACCESS:
      return { registry, words: `Replace the sign-in to ${name}`, replace: true, why: `The stored sign-in may not read ${image}, or there is no such image.${chosen}` }
  }
}

// otherName is the name under which a sign-in to registry would be stored, when that is
// another one. Docker looks a sign-in up by the name that the image has.
function otherName(registry: string): string | undefined {
  const stored = normalizeRegistry(registry).registry
  return stored === registry ? undefined : stored
}

// stateOf names the registry of an image that it keeps back when named asks for it.
function stateOf(image: ImageStatus, of?: ImageReference, chosenBy?: string, named = false): ImageState {
  const [status, label] = WORDS[image]
  const { registry = "", reason = "", retryAfter, due = false } = of ?? {}
  const again = retryAfter === undefined ? undefined : due ? "Checking again" : `Asked again at ${formatClock(retryAfter)}`
  if (of === undefined || image !== "unknown" || reason === "") return { image, status, label, again }
  const offer = offerOf(of, chosenBy)
  const from = named && offer !== undefined ? registryName(registry) : undefined
  const other = otherName(registry)
  if (reason === NEEDS_SIGN_IN) {
    // An image that was built on the host gets this answer too, and needs nothing.
    const state: ImageState = { image, status: "off", label: from === undefined ? "Not found, or private" : `${from}: not found, or private`, again }
    return other === undefined ? { ...state, offer, perhaps: true } : { ...state, or: `no sign-in reaches it under this name: write ${other} in place of ${registry}` }
  }
  const state = { image, status, label: `${from ?? label}: ${reason}`, again }
  return { ...state, offer, or: reason === LACKS_ACCESS ? "or there is no such image" : undefined }
}

// writerOf is who names the images of a project, unless Darkpanel does as for a database.
function writerOf(updates: ImageUpdates, project: string): string | undefined {
  switch (projectUpdate(updates, project)?.owner) {
    case "databases":
      return undefined
    case "stacks":
      return `Whoever writes the repository of stack ${project}`
    default:
      return `Whoever writes the Compose files of project ${project}`
  }
}

// containerState is how the image of the container called name stands. One
// made from an image ID follows no tag.
export function containerState(updates: ImageUpdates, name: string): ImageState {
  const c = updates.containers.find((u) => u.name === name)
  if (c === undefined) return stateOf("")
  const chosenBy = c.project === undefined ? `Whoever made container ${name}` : writerOf(updates, c.project)
  return stateOf(c.ref === "" ? "pinned" : c.status, updates.references.find((r) => r.ref === c.ref), chosenBy)
}

// projectStates are what there is to say of a project's images: an update,
// and each reason why the state of one is unknown, with the registry that keeps
// it back, since a project can have images of several. Empty when all are known
// and none has an update.
export function projectStates(updates: ImageUpdates, name: string): ImageState[] {
  const refs = updates.references.filter((r) => r.projects.includes(name))
  if (refs.length === 0) return [stateOf("")]
  const states = refs.filter((r) => r.status === "unknown").map((r) => stateOf("unknown", r, writerOf(updates, name), true))
  if (projectUpdate(updates, name)?.updateAvailable === true) states.unshift(stateOf("update_available"))
  return states.filter((s, i) => states.findIndex((o) => o.label === s.label) === i)
}

export const projectUpdate = (updates: ImageUpdates, name: string) => updates.projects.find((p) => p.project === name)

// The states a list can be narrowed to.
export const FILTERS = { all: "All", update_available: "Update available", unknown: "Unknown or not found" } as const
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
