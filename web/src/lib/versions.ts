import { useQuery } from "@tanstack/react-query"
import { HOSTS_QUERY_KEY, listHosts } from "@/api/client"

// useControllerVersion is the version of the controller, which is that of the agent of
// its own host: both are one binary. It is null while that is unknown.
export function useControllerVersion(): string | null {
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts, enabled: false })
  return hosts.data?.hosts.find((h) => h.isLocal)?.agentVersion ?? null
}

function compareParts(a: string, b: string): number {
  const [x, y] = [/^\d+$/.test(a), /^\d+$/.test(b)]
  if (x && y) return Number(a) - Number(b)
  if (x !== y) return x ? -1 : 1
  return a < b ? -1 : a > b ? 1 : 0
}

// isOlder compares two versions as Semantic Versioning orders them.
export function isOlder(a: string, b: string): boolean {
  const split = (v: string) => {
    const [plain = ""] = v.replace(/^v/, "").split("+")
    const at = plain.indexOf("-")
    return at === -1 ? { core: plain.split("."), pre: [] } : { core: plain.slice(0, at).split("."), pre: plain.slice(at + 1).split(".") }
  }
  const [x, y] = [split(a), split(b)]
  for (let i = 0; i < 3; i++) {
    const by = compareParts(x.core[i] ?? "0", y.core[i] ?? "0")
    if (by !== 0) return by < 0
  }
  if (x.pre.length === 0 || y.pre.length === 0) return x.pre.length > y.pre.length
  for (let i = 0; i < Math.max(x.pre.length, y.pre.length); i++) {
    const [p, q] = [x.pre[i], y.pre[i]]
    if (p === undefined || q === undefined) return p === undefined
    const by = compareParts(p, q)
    if (by !== 0) return by < 0
  }
  return false
}
