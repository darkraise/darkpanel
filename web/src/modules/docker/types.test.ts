import { expect, test } from "vitest"
import {
  DOCKER_ACTION_VERSION,
  DOCKER_MODULE,
  containerSegments,
  dockerKey,
  type ContainerState,
  type DockerMount,
  type DockerPort,
  type DockerUsage,
  type EndpointView,
  type EnvVar,
  type LogEvent,
  type Pruned,
  type PullEvent,
  type StatsEvent,
} from "./types"

test("the module id and the action version are the docker module's", () => {
  expect(DOCKER_MODULE).toBe("docker")
  expect(DOCKER_ACTION_VERSION).toBe(1)
})

test("dockerKey names the resource of one host", () => {
  expect(dockerKey("h1", "engine")).toEqual(["resource", "h1", "docker.engine"])
  expect(dockerKey("h2", "containers")).toEqual(["resource", "h2", "docker.containers"])
  expect(dockerKey("h2", "images")).toEqual(["resource", "h2", "docker.images"])
  expect(dockerKey("h3", "networks")).toEqual(["resource", "h3", "docker.networks"])
  expect(dockerKey("h3", "volumes")).toEqual(["resource", "h3", "docker.volumes"])
  expect(dockerKey("h4", "projects")).toEqual(["resource", "h4", "docker.projects"])
})

test("the counts keep an unhealthy and a restarting container apart", () => {
  const values = (...cs: { state: string; health?: string }[]) => containerSegments(cs).map((s) => `${s.label} ${s.value}`)
  expect(values({ state: "running" }, { state: "exited" })).toEqual(["Running 1", "Exited 1", "Other 0"])
  expect(values({ state: "running", health: "healthy" }, { state: "running", health: "unhealthy" })).toEqual(["Running 1", "Unhealthy 1", "Exited 0", "Other 0"])
  expect(values({ state: "running" }, { state: "restarting" }, { state: "created" })).toEqual(["Running 1", "Restarting 1", "Exited 0", "Other 1"])
})

// The types below have no fixture. Vitest strips types, so this test is
// checked by `pnpm typecheck`: a missing, misspelled or mistyped member of
// the agent's JSON fails the compilation of this file.
test("the smaller wire types carry every member the agent sends", () => {
  const port: DockerPort = { ip: "0.0.0.0", privatePort: 80, publicPort: 8080, proto: "tcp" }
  const usage: DockerUsage = { cpuPercent: 1.5, memUsage: 2, memLimit: 3 }
  const state: ContainerState = { id: "a1", name: "web", running: true }
  const env: EnvVar = { name: "TOKEN", value: "[redacted]" }
  const mount: DockerMount = { type: "volume", name: "data", source: "/var/lib/docker/volumes/data/_data", destination: "/data", rw: true }
  const endpoint: EndpointView = { network: "bridge", networkId: "n1", container: "web", endpointId: "e1", aliases: ["web"], ipv4: "172.17.0.2", ipv6: "fd00::2" }
  const log: LogEvent = { stream: "stderr", text: "failed" }
  const stats: StatsEvent = { read: "2026-10-30T00:00:00Z", cpuPercent: 1, memUsage: 2, memLimit: 3, netRx: 4, netTx: 5, pids: 6 }
  const pull: PullEvent = { status: "Downloading", id: "layer", progress: "[=>  ]", current: 1, total: 2 }
  const pullFailed: PullEvent = { status: "error", error: "denied" }
  const pruned: Pruned = { images: [{ id: "sha256:aa", tags: ["old:1"], size: 10 }], reclaimed: 10 }
  expect([port, usage, state, env, mount, endpoint, log, stats, pull, pullFailed, pruned]).toHaveLength(11)
  expect(JSON.parse(JSON.stringify(stats)) as StatsEvent).toEqual(stats)
})

test("containerSegments counts a container that fails its health check apart", () => {
  const all = [{ state: "running" }, { state: "running", health: "healthy" }, { state: "running", health: "unhealthy" }, { state: "exited" }, { state: "created" }]
  expect(containerSegments(all).map((s) => `${s.label} ${s.value}`)).toEqual(["Running 2", "Unhealthy 1", "Exited 1", "Other 1"])
  expect(containerSegments([{ state: "running" }]).map((s) => s.label)).toEqual(["Running", "Exited", "Other"])
})
