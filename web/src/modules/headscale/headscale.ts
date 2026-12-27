import { useMutation, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query"
import { ApiError, HOSTS_QUERY_KEY, listHosts, readAction } from "@/api/client"
import type { Host, ModuleState } from "@/api/types"
import { formatClock, formatTime } from "@/lib/format"
import { useReviews, type Review, type Reviews, type ReviewsOptions } from "@/lib/reviews"
import { USER_GUIDE } from "@/lib/user-guide"
import { CLOUDFLARE_ACTION_VERSION, cloudflareKey, type CloudflareAccountStatus } from "@/modules/cloudflare/types"
import type { Devices, HostOption, HostOptions, JoinKeys, Policy, Server, Servers, ServerStatus, Users } from "./types"

export const HEADSCALE = "headscale"
export const guideAt = (section: string) => `${USER_GUIDE}/modules/headscale.md#${section}`

// The names of the server's container and network, and of its volume, are the same on
// every host.
export const CONTAINER = "darkpanel-headscale"
export const VOLUME = "darkpanel-headscale-data"
export const PORT = 8080

// The start of every stored read's key. api/events.ts knows it.
export const headscaleKey = (...parts: string[]) => [HEADSCALE, ...parts] as const
// What asks every host has a key of its own: no change asks them again while somebody
// fills in a form.
export const askKey = (hostId: string, ...parts: string[]) => ["headscale-ask", hostId, ...parts] as const

export const readServers = () => readAction<Servers>("headscale.server.list", 1)
export const readStatus = (hostId: string) => readAction<ServerStatus>("headscale.server.status", 1, {}, hostId)
export const readPolicy = (hostId: string) => readAction<Policy>("headscale.policy.get", 1, {}, hostId)
export const askHosts = (hostId: string) => readAction<HostOptions>("headscale.host.list", 1, { hostId })

const LIST_REFRESH_MS = 30_000
const IDLE_REFRESH_MS = 60_000
const MOVING_REFRESH_MS = 5000
const STANDING_MS = 60_000

export const useServers = (enabled = true) => useQuery({ queryKey: headscaleKey("servers"), queryFn: readServers, refetchInterval: LIST_REFRESH_MS, enabled })

const moving = (s?: ServerStatus) => s !== undefined && s.deployed && (s.phase !== "ready" || s.busy !== "")

// useStatus asks the host itself, which takes up to 10 seconds.
export const useStatus = (hostId: string, enabled: boolean) =>
  useQuery({
    queryKey: headscaleKey("status", hostId),
    queryFn: () => readStatus(hostId),
    enabled,
    refetchInterval: ({ state }) => (moving(state.data) ? MOVING_REFRESH_MS : IDLE_REFRESH_MS),
  })

// useOf reads what the server of a host holds. enabled is whether that can be asked now.
const useOf = <T>(name: string, action: string, hostId: string, enabled: boolean) =>
  useQuery({ queryKey: headscaleKey(name, hostId), queryFn: () => readAction<T>(action, 1, {}, hostId), enabled, refetchInterval: IDLE_REFRESH_MS })

export const useDevices = (hostId: string, enabled = true) => useOf<Devices>("devices", "headscale.node.list", hostId, enabled)
export const useUsers = (hostId: string, enabled = true) => useOf<Users>("users", "headscale.user.list", hostId, enabled)
export const useKeys = (hostId: string, enabled = true) => useOf<JoinKeys>("keys", "headscale.key.list", hostId, enabled)
export const usePolicy = (hostId: string, enabled = true) => useOf<Policy>("policy", "headscale.policy.get", hostId, enabled)

const standingOf = (hostId: string) => ({ queryKey: askKey(hostId, "standing"), queryFn: () => askHosts(hostId), staleTime: STANDING_MS, retry: false })

// useStanding tells which devices of a server are hosts of the fleet, and which of these the
// controller reaches through its network. It asks every host, which takes up to 10 seconds, so
// what was answered less than a minute ago does.
export const useStanding = (hostId: string, enabled = true) => useQuery({ ...standingOf(hostId), enabled })

// askStanding asks them again when that was longer ago, and gives undefined when they cannot
// be asked.
export const askStanding = (client: QueryClient, hostId: string) => client.fetchQuery(standingOf(hostId)).catch(() => undefined)

export const useHosts = () => useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })

// useCheck reads the server of a host and its public name anew. The controller does it by
// itself about once a minute, and less often for the name.
export function useCheck() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (hostId: string) => readAction<Server>("headscale.server.check", 1, { hostId }),
    // The controller has stored what it found before it answers.
    onSettled: () => client.invalidateQueries({ queryKey: headscaleKey() }),
  })
}

// useCloudflare tells whether a Cloudflare account is connected, whose DNS records Darkpanel
// can change.
export function useCloudflare(): boolean {
  const account = useQuery({
    queryKey: cloudflareKey("account"),
    queryFn: () => readAction<CloudflareAccountStatus>("cloudflare.account.get", CLOUDFLARE_ACTION_VERSION, {}),
  })
  return account.data?.connected === true
}

export const hostPath = (hostId: string, page = "") => `/hosts/${encodeURIComponent(hostId)}${page}`
export const serverPath = (hostId: string, page = "") => `/headscale/${encodeURIComponent(hostId)}${page}`

export const moduleOf = (host: Host): ModuleState | undefined => host.modules.find((m) => m.id === HEADSCALE)

// The words of the controller for a module that the host's agent does not name.
const NOT_REPORTED = "not reported by the host yet"

// whyNotDeploy is what keeps a server off a host, or nothing.
export function whyNotDeploy(host: Host, server?: Server): string | undefined {
  const module = moduleOf(host)
  if (server?.deployed) return `Runs ${server.domain} already`
  if (!host.online) return "Offline"
  if (module === undefined || module.reason === NOT_REPORTED) return "Update its agent"
  if (!module.enabled) return "Turned off on this host"
  return module.available ? undefined : "Docker does not answer"
}

// dockerAnswers tells whether the module can be used on a host that has it turned on, for
// which it needs nothing but Docker.
export function dockerAnswers(host?: Host): boolean {
  const module = host && moduleOf(host)
  return module === undefined || !module.enabled || module.available
}

// when is a time of day, with its day when that is not today.
export function when(iso: string): string {
  return new Date(iso).toDateString() === new Date().toDateString() ? formatClock(iso) : formatTime(iso)
}

// A statement that starts with a name, such as "web-1 is offline", keeps its first letter.
const capital = (text: string) => (/^[a-z]+(?= )/.test(text) ? text[0]!.toUpperCase() + text.slice(1) : text)

// asSentences turns what an agent or the controller says into sentences: those are
// statements in lower case with a semicolon between them.
export const asSentences = (text: string) =>
  text
    .split("; ")
    .filter((s) => s !== "")
    .map((s) => (/[.?!]$/.test(s) ? capital(s) : `${capital(s)}.`))
    .join(" ")

export const devicesText = ({ nodes, nodesOnline }: Pick<Server, "nodes" | "nodesOnline">) => (nodes === null || nodesOnline === null ? "—" : `${nodesOnline} of ${nodes} online`)

// ---- Changes

// ServerReview is a change of the server of a host.
export interface ServerReview extends Review {
  hostId: string
  // Whether the host's agent makes the change; the controller does otherwise.
  agent?: boolean
  // What is said when the change failed and nothing of it stands.
  unchanged?: string
  // What is said in its place when a host made the change, or may have, and still ended it as
  // failed, as when the server went silent right after.
  doubtful?: string
}

// useServerReviews is useReviews for the changes of servers. Nothing tells the controller
// that one has ended, so it is asked to look at the server and its name then.
export function useServerReviews(onLeave: () => void, more: Pick<ReviewsOptions<ServerReview>, "onCompleted" | "later"> = {}): Reviews<ServerReview> {
  const check = useCheck()
  return useReviews<ServerReview>({ queryKey: headscaleKey(), onLeave, onEnded: ({ hostId }) => check.mutate(hostId), ...more })
}

type Of = Pick<Server, "hostId" | "host" | "domain">

const RESTART = "headscale.server.restart"
export const RESTARTS = "The server restarts. That takes about two seconds."

export const startOf = ({ hostId, domain }: Of): ServerReview => ({ hostId, agent: true, action: RESTART, title: `Start ${domain}`, input: {}, done: `${domain} runs again` })

export const restartOf = ({ hostId, domain }: Of): ServerReview => ({
  hostId, agent: true, action: RESTART, title: `Restart ${domain}`, input: {}, note: RESTARTS, done: `${domain} was restarted`,
})

export const enableOf = ({ hostId, host }: Of): ServerReview => ({
  hostId, action: "core.module.enable", title: `Enable Headscale on ${host}`, input: { hostId, moduleId: HEADSCALE }, done: `Darkpanel looks after the server on ${host} again`,
})

export const publishOf = ({ hostId, domain }: Of): ServerReview => ({
  hostId, action: "headscale.server.publish", title: `Publish ${domain}`, input: { hostId }, doing: "Setting up the proxy host and its certificate", done: `${domain} is published`,
  unchanged: "Nothing was left behind.",
})

export const unpublishOf = ({ hostId, domain }: Of): ServerReview => ({
  hostId, action: "headscale.server.unpublish", title: `Stop publishing ${domain}`, input: { hostId }, done: `${domain} is no longer published`,
})

export const websocketsOf = ({ hostId, domain }: Of): ServerReview => ({
  hostId, agent: true, action: "npm.proxyhost.websockets", title: `Turn on WebSockets for ${domain}`, input: { domain, websockets: true }, done: `WebSockets are on for ${domain}`,
})

// updateOf brings the release that this one of Darkpanel runs.
export const updateOf = ({ hostId, domain, version, updateAvailable }: Of & Pick<Server, "version" | "updateAvailable">): ServerReview => ({
  hostId, agent: true, action: "headscale.server.update", title: `Update ${domain} to ${updateAvailable}`, input: {}, note: "The data is copied first.", doing: "Copying the data, then starting the new release.",
  done: `${domain} runs Headscale ${updateAvailable}`, unchanged: `${domain} runs Headscale ${version}, as before.`, doubtful: `Look at its version: it may run ${updateAvailable} all the same.`,
})

// renewKeyOf gives Darkpanel another key. Without force a key that is good stays.
export const renewKeyOf = ({ hostId, domain }: Of, force = false): ServerReview => ({
  hostId, agent: true, action: "headscale.apikey.renew", title: `Renew the API key of ${domain}`, input: force ? { force } : {}, done: `Darkpanel has a new API key of ${domain}`,
})

// dropOlderKeyOf renews nothing while Darkpanel's own key is good, and deletes what an earlier renewal left.
export const dropOlderKeyOf = ({ hostId, domain }: Of): ServerReview => ({
  hostId, agent: true, action: "headscale.apikey.renew", title: `Delete the older API key of ${domain}`, input: {}, done: `The older API key of ${domain} was deleted`,
})

export const addLineOf = ({ hostId, domain }: Of, base: string): ServerReview => ({
  hostId, agent: true, action: "headscale.policy.set", title: `Add the line to the policy of ${domain}`, input: { base, addCacheLine: true }, done: "The line is in the policy",
})

export const keptName = ({ keptDomain }: Pick<Server, "keptDomain">) => (keptDomain === "" ? "an earlier server" : keptDomain)

export const removeOf = ({ hostId, host, domain }: Of, deleteData: boolean): ServerReview => ({
  hostId, agent: true, action: "headscale.server.remove", title: `Remove the server ${domain}`, input: deleteData ? { deleteData } : {}, done: `Headscale was removed from ${host}`,
})

export const deleteDataOf = (server: Server): ServerReview => ({
  hostId: server.hostId, agent: true, action: "headscale.data.delete", title: `Delete the data of ${keptName(server)}`, input: {}, done: `The data of ${keptName(server)} is deleted`,
})

// ---- What forms ask

export const DEFAULT_BASE = "tailnet.internal"
export const DEFAULT_TAG = "tag:server"

const DNS_NAME = /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$/

const isName = (name: string) => name.length <= 253 && DNS_NAME.test(name)

const HTTPS = "https://"

// isAddress tells whether url is where a server can be, https and a name, and nothing else.
export const isAddress = (url: string) => url.startsWith(HTTPS) && isName(url.slice(HTTPS.length))

const nameProblem = (name: string, example: string) => (isName(name) ? undefined : `Enter a lower-case DNS name, such as ${example}.`)

export const baseProblem = (base: string) => nameProblem(base, DEFAULT_BASE)

export const domainProblem = (domain: string, base: string) =>
  nameProblem(domain, "hs.example.com") ?? (domain === base || domain.endsWith(`.${base}`) ? "The server's name must not be what device names end in, nor lie below it." : undefined)

// atFields shows a refusal that names no field at the field that it is about, as
// sentences.
export const atFields = (fields: Record<string, string>) => (err: unknown) => {
  const field = err instanceof ApiError && err.fields.length === 0 ? fields[err.code] : undefined
  return err instanceof ApiError && field !== undefined ? new ApiError(err.status, err.code, err.message, [{ path: `/${field}`, message: asSentences(err.message) }]) : err
}

// refusedWhole is what was refused of a list as a whole. A refusal of one of its items stands
// at that item.
export const refusedWhole = (refused: Record<string, string>, list: string) => (Object.keys(refused).some((f) => f.startsWith(`${list}/`)) ? undefined : refused[list])

// ---- Hosts that join

const LOG_OUT = "Log it out on its Tailscale tab first."

const LEFT_OUT: Record<Exclude<HostOption["state"], "ready" | "missing" | "elsewhere">, string> = {
  joined: "In this network",
  starting: "Tailscale is still starting",
  offline: "Offline",
  off: "Turned off on this host",
  old: "Update its agent",
}

// leftOut is why a host cannot join the network of a server, or nothing.
export function leftOut({ state, server: at }: HostOption, { url }: Pick<Server, "url">): string | undefined {
  if (state === "ready" || state === "missing") return undefined
  if (state !== "elsewhere") return LEFT_OUT[state]
  return at === url ? `Signed in to an earlier server of this name. ${LOG_OUT}` : `In another network. ${LOG_OUT}`
}

// The hosts that can join first, those without Tailscale after the others.
const RANK: Partial<Record<HostOption["state"], number>> = { ready: 0, missing: 1 }
export const readyFirst = (hosts: HostOption[]) => [...hosts].sort((a, b) => (RANK[a.state] ?? 2) - (RANK[b.state] ?? 2))

const NOTES: Partial<Record<HostOption["notes"][number], string[]>> = {
  ssh: ["Tailscale SSH is on: the policy of this network decides who gets a shell."],
  controller: ["This host runs the controller.", "Signing in here by Tailscale identity stops.", "So does Join the tailnet for new hosts."],
  serverHost: ["Upstream does not support a server that is a member of its own network.", "Routes, relays and names may misbehave on this host."],
  client: ["Its Tailscale is older than 1.104.", "It loses its addresses when it restarts while the server is down."],
  expired: ["Its sign-in in another network has ended.", "Once it joins here, extending its key there no longer brings it back."],
}

// beforeJoining is what to know before a host joins.
export const beforeJoining = ({ notes }: HostOption) => notes.flatMap((n) => NOTES[n] ?? [])
