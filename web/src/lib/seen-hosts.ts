import { useQuery } from "@tanstack/react-query"
import { ApiError, HOSTS_QUERY_KEY, listHosts } from "@/api/client"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"

// useSeenHosts is the host list for a page about what belongs to hosts. none is
// true for a member who sees no host; the controller refuses such a member the
// page's own reads, so they wait until ready.
export function useSeenHosts() {
  const admin = isAdmin(useSession().session)
  const { data, error, isPending } = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const none = !admin && (data?.hosts.length === 0 || (error instanceof ApiError && error.code === "auth.forbidden"))
  return { hosts: data?.hosts ?? [], none, ready: admin || (!isPending && !none) }
}
