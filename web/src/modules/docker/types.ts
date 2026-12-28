import { queryOptions } from "@tanstack/react-query"
import { readResource } from "@/api/client"
import type { ComposeIssue } from "@/api/types"
import type { Status } from "@/components/visual/status"

export const DOCKER_MODULE = "docker"
export const DOCKER_ACTION_VERSION = 1

export function dockerKey(hostId: string, resource: "engine" | "containers" | "images" | "networks" | "volumes" | "projects" | "updates" | "registries"): string[] {
  return ["resource", hostId, "docker." + resource]
}

const LIST_REFRESH_MS = 30_000

// A container also stops without a change of Darkpanel, so what is shown of the containers
// is read again while somebody looks at it.
export const WHILE_SHOWN = { refetchInterval: LIST_REFRESH_MS, refetchOnWindowFocus: true } as const

// dockerList reads one of a host's Docker lists.
export const dockerList = <T>(hostId: string, resource: "containers" | "images" | "networks" | "volumes" | "projects") =>
  queryOptions({
    queryKey: dockerKey(hostId, resource),
    queryFn: () => readResource<T>(hostId, DOCKER_MODULE, resource),
    ...WHILE_SHOWN,
  })

export interface DockerEngine {
  available: boolean
  reason?: string
  version?: string
  apiVersion?: string
  os?: string
  arch?: string
  containers: number
  running: number
  images: number
  composeIssue?: ComposeIssue
}

export interface DockerPort {
  ip?: string
  privatePort: number
  publicPort?: number
  proto: string
}

export interface DockerUsage {
  cpuPercent: number
  memUsage: number
  memLimit: number
}

export interface DockerContainer {
  id: string
  name: string
  image: string
  imageId: string
  state: string
  status: string
  created: string
  ports: DockerPort[]
  labels?: Record<string, string>
  project?: string
  service?: string
  owner?: string
  usage?: DockerUsage
  health?: ContainerHealth["status"]
}

// ContainerHealth is what the healthcheck of a running container says, with its last run.
export interface ContainerHealth {
  status: "starting" | "healthy" | "unhealthy"
  failingStreak: number
  exitCode: number
  output?: string
}

export interface DockerImage {
  id: string
  tags: string[]
  digests: string[]
  size: number
  created: string
  containers: string[]
  dangling: boolean
}

export interface DockerNetwork {
  id: string
  name: string
  driver: string
  scope: string
  internal: boolean
  ipv6: boolean
  subnets: string[]
  containers: string[]
  owner?: string
  created: string
}

export interface DockerVolume {
  name: string
  driver: string
  mountpoint: string
  created: string
  labels?: Record<string, string>
  containers: string[]
  owner?: string
}

export interface DockerProject {
  name: string
  directory: string
  files: string[]
  envFiles: string[]
  profiles: string[]
  configHash: string
  hashChanged: boolean
  containers: string[]
  // Why no Compose action runs the project's files.
  filesIssue?: string
  running: number
  unhealthy?: number
  firstSeen: string
  // When a Compose action of Darkpanel last changed the project, and in which change.
  lastRun?: string
  lastChange?: string
}

// RegistrySignIn is one sign-in of docker.registry.list. unchecked says that the registry
// takes any password or did not say, and unreadable that the agent cannot open the stored
// one.
export interface RegistrySignIn {
  registry: string
  user: string
  setAt: string
  state: "accepted" | "unchecked" | "refused" | "unreadable"
  stateAt: string
}

export interface ContainerState {
  id: string
  name: string
  running: boolean
}

export interface EnvVar {
  name: string
  value: string
}

export interface DockerMount {
  type: string
  name?: string
  source: string
  destination: string
  rw: boolean
}

export interface EndpointView {
  network: string
  networkId: string
  container: string
  endpointId?: string
  aliases?: string[]
  ipv4?: string
  ipv6?: string
}

export interface ContainerDetail {
  id: string
  name: string
  image: string
  imageId: string
  created: string
  state: string
  running: boolean
  health?: ContainerHealth
  startedAt?: string
  finishedAt?: string
  exitCode: number
  restartPolicy?: string
  cmd?: string[]
  entrypoint?: string[]
  workingDir?: string
  user?: string
  env: EnvVar[]
  labels?: Record<string, string>
  ports: DockerPort[]
  // What the running container is set up to publish and Docker does not.
  unpublishedPorts?: DockerPort[]
  mounts: DockerMount[]
  networks: EndpointView[]
  // The container whose network this one uses in place of its own.
  networkOf?: string
  // It runs without that network now.
  networkLost?: boolean
  // That container no longer exists, so this one cannot start again.
  networkGone?: boolean
  project?: string
  service?: string
  owner?: string
}

export interface LogEvent {
  stream: "stdout" | "stderr"
  text: string
}

export interface StatsEvent {
  read: string
  cpuPercent: number
  memUsage: number
  memLimit: number
  netRx: number
  netTx: number
  pids: number
}

export interface PullEvent {
  status: string
  id?: string
  progress?: string
  current?: number
  total?: number
  error?: string
}

export interface Pruned {
  images: { id: string; tags: string[]; size: number }[]
  reclaimed: number
}

export function containerStatus(state: string): Status {
  switch (state) {
    case "running":
      return "ok"
    case "exited":
    case "dead":
      return "error"
    case "restarting":
    case "paused":
    case "removing":
      return "warn"
    default:
      return "off"
  }
}

// containerPill is a container's state with what its healthcheck says of it: Docker calls
// one that fails its check running all the same.
export function containerPill(state: string, health?: string): { status: Status; label: string } {
  return state === "running" && health === "unhealthy" ? { status: "warn", label: "Unhealthy" } : { status: containerStatus(state), label: state.charAt(0).toUpperCase() + state.slice(1) }
}

// hasProcess tells whether Docker counts a container as running: one that it is
// about to start again, or that is paused, can be stopped and not removed.
export const hasProcess = (c: { state: string }) => ["running", "restarting", "paused"].includes(c.state)

export function containerSegments(containers: { state: string; health?: string }[]): { status: Status; label: string; value: number }[] {
  const count = (pred: (state: string) => boolean) => containers.filter((c) => pred(containerPill(c.state, c.health).label)).length
  const unhealthy = count((s) => s === "Unhealthy")
  const running = count((s) => s === "Running") + unhealthy
  const restarting = count((s) => s === "Restarting")
  const exited = count((s) => s === "Exited" || s === "Dead")
  return [
    { status: "ok", label: "Running", value: running - unhealthy },
    ...(unhealthy > 0 ? [{ status: "warn" as const, label: "Unhealthy", value: unhealthy }] : []),
    ...(restarting > 0 ? [{ status: "warn" as const, label: "Restarting", value: restarting }] : []),
    { status: "error", label: "Exited", value: exited },
    { status: "off", label: "Other", value: containers.length - running - restarting - exited },
  ]
}
