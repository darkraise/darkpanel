import type { QueryClient, QueryKey } from "@tanstack/react-query"
import { ALERT_RULES_QUERY_KEY } from "@/lib/alerts"
import { CHANNELS_QUERY_KEY } from "@/lib/notify"
import { changeInProgress, GROUPS_QUERY_KEY, HOSTS_QUERY_KEY, MONITORS_QUERY_KEY, SIGN_IN_SETTINGS_QUERY_KEY, USERS_QUERY_KEY } from "./client"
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

// Refetching a plan posts a new one, and what a WireGuard form asked the hosts holds
// what somebody is choosing from.
const NOT_REFETCHED = ["plan", "wireguard-ask"]

// isNewEnd reports whether change has ended and nobody told so before of what is
// refetched under queryKey. The dialog that applied it tells it, and so does the
// event stream up to a second later: whichever comes second would only send the
// same requests again. A change that goes on, as with its undo, ends anew. The
// state told last stays in the client's cache, for the minutes that it matters.
export function isNewEnd(client: QueryClient, { id, state }: Pick<Change, "id" | "state">, queryKey: QueryKey): boolean {
  const told = ["told", id, queryKey]
  const before = client.getQueryData(told)
  client.setQueryData(told, state)
  return !changeInProgress({ state }) && state !== before
}

// headscaleKeys names what is shown of the Headscale servers when a change of one, or of
// the Nginx Proxy Manager that publishes it, has ended.
function headscaleKeys({ action, state }: Record<"action" | "state", string>): QueryKey[] {
  return /^(headscale|npm)\./.test(action) && !changeInProgress({ state }) ? [["headscale"]] : []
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
// NOT_REFETCHED. The returned function closes the stream.
export function connectEvents(client: QueryClient, factory: EventSourceFactory = (url) => new EventSource(url)): () => void {
  let source: EventSource
  let timer: ReturnType<typeof setTimeout> | undefined
  let delay = MIN_RETRY_MS
  let stopped = false

  // cloudflareKeys names what was read at Cloudflare when a change that may have
  // written there has ended. Any other event leaves it alone, because Cloudflare
  // counts the requests of a refetch.
  function cloudflareKeys({ changeId, action, state }: Record<"changeId" | "action" | "state", string>): QueryKey[] {
    const queryKey = ["cloudflare"]
    return /^(cloudflare|panel)\./.test(action) && isNewEnd(client, { id: changeId, state }, queryKey) ? [queryKey] : []
  }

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
        for (const queryKey of keys(data)) void client.invalidateQueries({ queryKey })
      })
    }
    // A change applied elsewhere may be a user, group, sign-in, channel, rule
    // or monitor change, whose pages have no event of their own.
    on("change", ["changeId", "action", "state"], (d) => [
      ["changes"],
      ["change", d.changeId],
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
    ])
    on("composite.step", ["changeId"], (d) => [["change", d.changeId], ["steps", d.changeId]])
    on("host", [], () => [HOSTS_QUERY_KEY])
    on("module", ["hostId"], (d) => [HOSTS_QUERY_KEY, ["resource", d.hostId]])
    next.addEventListener("reset", refetchAll)
    next.addEventListener("open", () => {
      delay = MIN_RETRY_MS
      if (refetchOnOpen) {
        refetchOnOpen = false
        refetchAll()
      }
    })
    next.addEventListener("error", () => {
      if (stopped || next.readyState !== CLOSED) return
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
