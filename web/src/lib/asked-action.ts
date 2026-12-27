import type { QueryClient } from "@tanstack/react-query"
import { changeQueryKey, HOSTS_QUERY_KEY } from "@/api/client"
import type { Change, HostList } from "@/api/types"

const ACTION = /^\/api\/v1(?:\/hosts\/([^/]+))?\/actions\/([^/]+)\//
const FILE = /^\/api\/v1\/hosts\/([^/]+)\/files\/([^/?]+)/
const CHANGE = /^\/api\/v1\/changes\/([^/]+)\/([^/?]+)/

// askedAction names what a request to path does, as the audit log does, and the
// host it does it on, by what the page has read of both.
export function askedAction(client: QueryClient, path: string): string | undefined {
  const on = (action: string, host: string | null) => {
    if (host === null) return action
    const name = client.getQueryData<HostList>(HOSTS_QUERY_KEY)?.hosts.find((h) => h.id === host)?.name
    return `${action} on ${name ?? host}`
  }
  const [, host, action] = ACTION.exec(path) ?? []
  if (action !== undefined) return on(decodeURIComponent(action), host === undefined ? null : decodeURIComponent(host))
  const [, of, op] = FILE.exec(path) ?? []
  if (of !== undefined) return on(`console.file.${op}`, decodeURIComponent(of))
  const [, id, verb = ""] = CHANGE.exec(path) ?? []
  const change = id === undefined ? undefined : client.getQueryData<Change>(changeQueryKey(decodeURIComponent(id)))
  return change === undefined ? undefined : on(`${verb.charAt(0).toUpperCase()}${verb.slice(1)}: ${change.action}`, change.hostId)
}
