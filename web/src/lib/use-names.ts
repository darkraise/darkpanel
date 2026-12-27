import { useQuery } from "@tanstack/react-query"
import { GROUPS_QUERY_KEY, HOSTS_QUERY_KEY, TOKENS_QUERY_KEY, USERS_QUERY_KEY, listGroups, listHosts, listTokens, listUsers } from "@/api/client"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"

export interface Names {
  host: (id: string) => string
  actor: (actor: string) => string
  // named is the name of the object with this id of a core action.
  named: (action: string, id: string) => string
}

// useNames puts names in the place of the ids that the records of changes hold.
// An id without a name, as of a host that was deleted, stays as it is, but a user who is
// not in the list was deleted. Below admin
// nobody may list the users, the groups and the tokens of others, so a member reads
// that another user did it, or an API token: one that is not in the list may have
// been its own, as old tokens are deleted.
export function useNames(): Names {
  const { session } = useSession()
  const enabled = isAdmin(session)
  const member = session !== null && !enabled
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const users = useQuery({ queryKey: USERS_QUERY_KEY, queryFn: listUsers, enabled })
  const tokens = useQuery({ queryKey: TOKENS_QUERY_KEY, queryFn: listTokens, enabled: session !== null })
  const groups = useQuery({ queryKey: GROUPS_QUERY_KEY, queryFn: listGroups, enabled })
  const host = (id: string) => hosts.data?.hosts.find((h) => h.id === id)?.name ?? id
  const actor = (actor: string) => {
    const at = actor.indexOf(":")
    const id = actor.slice(at + 1)
    switch (actor.slice(0, at)) {
      case "user":
        if (id === session?.user.id) return session.user.username
        return users.data?.users.find((u) => u.id === id)?.username ?? (member ? "another user" : users.data === undefined ? actor : "a deleted user")
      case "token": {
        const name = tokens.data?.tokens.find((t) => t.id === id)?.name
        if (name !== undefined) return `API token ${name}`
        return member && tokens.data !== undefined ? "an API token" : actor
      }
      case "local":
        return id.startsWith("root@") ? `root on ${host(id.slice("root@".length))}` : actor
      default:
        return actor
    }
  }
  const named = (action: string, id: string) => {
    if (action.startsWith("core.group.")) return groups.data?.groups.find((g) => g.id === id)?.name ?? id
    if (action.startsWith("core.token.")) return tokens.data?.tokens.find((t) => t.id === id)?.name ?? id
    return id
  }
  return { host, actor, named }
}
