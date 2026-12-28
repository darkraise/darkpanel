import type { QueryClient, QueryKey } from "@tanstack/react-query"
import { ALERT_RULES_QUERY_KEY } from "@/lib/alerts"
import { refetchAfter } from "@/lib/change-end"
import { awaitsWord } from "@/lib/change-state"
import { CHANNELS_QUERY_KEY } from "@/lib/notify"
import { changeInProgress, changeQueryKey, stepsQueryKey, GROUPS_QUERY_KEY, HOSTS_QUERY_KEY, MONITORS_QUERY_KEY, SIGN_IN_SETTINGS_QUERY_KEY, USERS_QUERY_KEY } from "./client"
import type { Change } from "./types"

export type EventSourceFactory = (url: string) => EventSource

// EventSource.CLOSED, spelled out because the factory may not build a real
// EventSource.
const CLOSED = 2
const MIN_RETRY_MS = 1000
const MAX_RETRY_MS = 30_000

// parse returns an event's data when it is a JSON object whose fields are
// strings, and null otherwise.
function parse<K extends string>(event: MessageEvent, fields: readonly K[]): Record<K, string> | null {
  if (typeof event.data !== "string") return null
  let data: unknown
  try {
    data = JSON.parse(event.data)
  } catch {
    return null
  }
  if (typeof data !== "object" || data === null || Array.isArray(data)) return null
  const record = data as Record<string, unknown>
  return fields.every((field) => typeof record[field] === "string") ? (record as Record<K, string>) : null
}

// Refetching a plan posts a new one, and what a WireGuard or Headscale form asked the
// hosts holds what somebody is choosing from.
const NOT_REFETCHED = ["plan", "wireguard-ask", "headscale-ask"]

// cloudflareKeys names what was read at Cloudflare when a change that may have
// written there has ended. Any other event leaves it alone, because Cloudflare
// counts the requests of a refetch.
function cloudflareKeys({ action, state }: Record<"action" | "state", string>): QueryKey[] {
  return /^(cloudflare|panel)\./.test(action) && !changeInProgress({ state }) ? [["cloudflare"]] : []
}

// headscaleKeys names what is shown of the Headscale servers when a change of one, or of
// the Nginx Proxy Manager that publishes it, has ended.
function headscaleKeys({ action, state }: Record<"action" | "state", string>): QueryKey[] {
  return /^(headscale|npm)\./.test(action) && !changeInProgress({ state }) ? [["headscale"]] : []
}

// refetchDockerLists reads the Docker lists of the host of a change that has ended, as
// that of a stack or a database starts and removes containers too. A tab that nobody
// looks at reads them when it is looked at. The page of one container is left alone: it
// would close the dialog that tells of the container's removal.
function refetchDockerLists(client: QueryClient, { hostId, state }: Partial<Record<string, string>>) {
  if (!hostId || state === undefined || changeInProgress({ state })) return
  void client.invalidateQueries({
    predicate: ({ queryKey: [kind, host, read] }) =>
      kind === "resource" && host === hostId && String(read).startsWith("docker.") && read !== "docker.container",
    refetchType: document.visibilityState === "hidden" ? "none" : "active",
  })
}

// changeKeys names what a change that has come to a state may alter. One applied elsewhere
// may be a user, group, sign-in, channel, rule or monitor change, whose pages have no event
// of their own.
const changeKeys = (d: Record<"changeId" | "action" | "state", string>): QueryKey[] => [
  ["changes"],
  changeQueryKey(d.changeId),
  ["audit"],
  USERS_QUERY_KEY,
  GROUPS_QUERY_KEY,
  SIGN_IN_SETTINGS_QUERY_KEY,
  CHANNELS_QUERY_KEY,
  ALERT_RULES_QUERY_KEY,
  MONITORS_QUERY_KEY,
  ["wireguard"],
  ...cloudflareKeys(d),
  ...headscaleKeys(d),
]

const FOLLOW_MS = 3000

const isOpen = (change: Change) => changeInProgress(change) || awaitsWord(change)

// followChanges stands in for the event stream while it is not open, such as in a tab that
// the controller gives none: it reads the changes that the page shows running again, and
// refetches what an event would once one has ended. A tab that nobody looks at waits.
export function followChanges(client: QueryClient): () => void {
  async function follow({ id }: Change) {
    // A read that takes longer than the interval is waited for.
    void client.invalidateQueries({ queryKey: stepsQueryKey(id) }, { cancelRefetch: false })
    await client.refetchQueries({ queryKey: changeQueryKey(id), exact: true }, { cancelRefetch: false })
    const now = client.getQueryData<Change>(changeQueryKey(id))
    if (now === undefined || isOpen(now)) return
    refetchAfter(client, { id, state: now.state }, [...changeKeys({ changeId: id, action: now.action, state: now.state }), stepsQueryKey(id)])
    refetchDockerLists(client, { hostId: now.hostId ?? undefined, state: now.state })
  }
  const timer = setInterval(() => {
    if (document.visibilityState === "hidden") return
    const shown = client.getQueryCache().findAll({ queryKey: ["change"], type: "active" })
    for (const { state } of shown) {
      const change = state.data as Change | undefined
      if (change !== undefined && isOpen(change)) void follow(change)
    }
  }, FOLLOW_MS)
  return () => clearInterval(timer)
}

// connectEvents keeps the controller's event stream open and refetches the
// queries each event names (spec 1.6). While the browser reconnects on its
// own it sends the last id it saw, so the controller replays what was missed
// or sends a reset. A refused reconnect (429, a proxy's 502) leaves the
// EventSource closed for good, so a closed source is reopened with a growing
// delay, and a reopened stream refetches like a reset when it first opens,
// because its first request carries no last id; its own later reconnects
// carry one. An event whose data cannot be read names nothing, so it
// refetches like a reset too. Open queries are refetched, but for those of
// NOT_REFETCHED. onLive hears whether the stream is open, each time that it is
// known. The returned function closes the stream.
export function connectEvents(
  client: QueryClient,
  factory: EventSourceFactory = (url) => new EventSource(url),
  onLive: (live: boolean) => void = () => undefined,
): () => void {
  let source: EventSource
  let timer: ReturnType<typeof setTimeout> | undefined
  let delay = MIN_RETRY_MS
  let stopped = false

  function refetchAll() {
    void client.invalidateQueries({ predicate: (query) => !NOT_REFETCHED.includes(String(query.queryKey[0])) })
  }

  function attach(next: EventSource, reopened: boolean) {
    source = next
    let refetchOnOpen = reopened
    function on<K extends string>(type: string, fields: readonly K[], keys: (data: Record<K, string>) => QueryKey[]) {
      next.addEventListener(type, (event: MessageEvent) => {
        const data = parse(event, fields)
        if (data === null) {
          refetchAll()
          return
        }
        const { changeId: id, state }: Partial<Record<string, string>> = data
        refetchAfter(client, { id, state }, keys(data))
        if (type === "change") refetchDockerLists(client, data)
      })
    }
    on("change", ["changeId", "action", "state"], changeKeys)
    on("composite.step", ["changeId"], (d) => [["change", d.changeId], ["steps", d.changeId]])
    on("host", [], () => [HOSTS_QUERY_KEY])
    on("module", ["hostId"], (d) => [HOSTS_QUERY_KEY, ["resource", d.hostId]])
    next.addEventListener("reset", refetchAll)
    next.addEventListener("open", () => {
      delay = MIN_RETRY_MS
      onLive(true)
      if (refetchOnOpen) {
        refetchOnOpen = false
        refetchAll()
      }
    })
    next.addEventListener("error", () => {
      if (stopped) return
      onLive(false)
      if (next.readyState !== CLOSED) return
      timer = setTimeout(() => {
        timer = undefined
        attach(factory("/api/v1/events"), true)
      }, delay)
      delay = Math.min(delay * 2, MAX_RETRY_MS)
    })
  }

  attach(factory("/api/v1/events"), false)
  return () => {
    stopped = true
    if (timer !== undefined) clearTimeout(timer)
    source.close()
  }
}
