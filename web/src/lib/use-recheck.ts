import { useEffect } from "react"
import { useQueries, useQueryClient } from "@tanstack/react-query"
import { HOSTS_QUERY_KEY, getAvailability } from "@/api/client"
import type { Host } from "@/api/types"

const RECHECK_MS = 10_000

// useRecheck asks for the unavailable modules of a host again while one of its
// pages is open, so that a package installed by hand is noticed. The controller
// asks the host and records the answer, which the list of hosts then holds.
export function useRecheck(host: Host | undefined) {
  const queryClient = useQueryClient()
  const waiting = host?.online ? host.modules.filter((m) => m.enabled && !m.available).map((m) => m.id) : []
  const came = useQueries({
    queries: waiting.map((id) => ({
      queryKey: ["availability", host?.id, id, "recheck"],
      queryFn: () => getAvailability(host?.id ?? "", id),
      refetchInterval: RECHECK_MS,
      staleTime: 0,
    })),
    combine: (answers) => answers.flatMap(({ data }) => (data?.available === true ? [data.module] : [])).join(),
  })
  useEffect(() => {
    if (came !== "") void queryClient.invalidateQueries({ queryKey: HOSTS_QUERY_KEY })
  }, [came, queryClient])
}
