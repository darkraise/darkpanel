import { useEffect } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { HOSTS_QUERY_KEY, getAvailability } from "@/api/client"
import type { Host } from "@/api/types"

const RECHECK_MS = 10_000

// useRecheck asks for an unavailable module again while it is on the page, so
// that a package installed by hand is noticed. The controller asks the host and
// records the answer. Without a module it does nothing.
export function useRecheck(host: Host, moduleId: string | undefined) {
  const queryClient = useQueryClient()
  const { data } = useQuery({
    queryKey: ["availability", host.id, moduleId, "recheck"],
    queryFn: () => getAvailability(host.id, moduleId ?? ""),
    enabled: moduleId !== undefined && host.online,
    refetchInterval: RECHECK_MS,
    staleTime: 0,
  })
  const changed = moduleId !== undefined && data?.available === true
  useEffect(() => {
    if (changed) void queryClient.invalidateQueries({ queryKey: HOSTS_QUERY_KEY })
  }, [changed, queryClient])
}
