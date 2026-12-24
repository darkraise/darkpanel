import { useQuery } from "@tanstack/react-query"
import { HOSTS_QUERY_KEY, TOKENS_QUERY_KEY, USERS_QUERY_KEY, listHosts, listTokens, listUsers } from "@/api/client"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"

export interface Names {
  host: (id: string) => string
  actor: (actor: string) => string
}

// useNames puts names in the place of the ids that the records of changes hold.
// An id without a name, as of a host that was deleted, stays as it is, and so do
// users and tokens below admin, who may not list them.
export function useNames(): Names {
  const { session } = useSession()
  const enabled = isAdmin(session)
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const users = useQuery({ queryKey: USERS_QUERY_KEY, queryFn: listUsers, enabled })
  const tokens = useQuery({ queryKey: TOKENS_QUERY_KEY, queryFn: listTokens, enabled })
  const host = (id: string) => hosts.data?.hosts.find((h) => h.id === id)?.name ?? id
  const actor = (actor: string) => {
    const at = actor.indexOf(":")
    const id = actor.slice(at + 1)
    switch (actor.slice(0, at)) {
      case "user":
        return id === session?.user.id ? session.user.username : (users.data?.users.find((u) => u.id === id)?.username ?? actor)
      case "token": {
        const name = tokens.data?.tokens.find((t) => t.id === id)?.name
        return name === undefined ? actor : `API token ${name}`
      }
      case "local":
        return id.startsWith("root@") ? `root on ${host(id.slice("root@".length))}` : actor
      default:
        return actor
    }
  }
  return { host, actor }
}
