import type { QueryClient, QueryKey } from "@tanstack/react-query"

// Cloudflare counts the requests of a refetch.
const isCounted = (queryKey: QueryKey) => queryKey[0] === "cloudflare"

// refetchAfter refetches what is under each of queryKeys, since the change id has come to
// state. What was read at Cloudflare it refetches once for that state, although two tell
// of the end of a change: the dialog that applied it, and the event stream up to a second
// later. The state it was read for stays in the client's cache for some minutes.
export function refetchAfter(client: QueryClient, { id, state }: { id?: string; state?: string }, queryKeys: QueryKey[]) {
  const told = ["told", id]
  const read = client.getQueryData(told) === state
  if (!read) client.setQueryData(told, queryKeys.some(isCounted) ? state : "")
  for (const queryKey of queryKeys) if (!read || !isCounted(queryKey)) void client.invalidateQueries({ queryKey })
}
