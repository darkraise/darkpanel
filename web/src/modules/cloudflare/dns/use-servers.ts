import { useQueries, useQuery, type UseQueryResult } from "@tanstack/react-query"
import { ApiError, HOSTS_QUERY_KEY, listHosts } from "@/api/client"
import type { Host } from "@/api/types"
import { readProxyHostList } from "@/modules/npm/list-replies"
import { NPM_MODULE, npmKey, type ProxyHostList } from "@/modules/npm/types"
import { serves } from "./dns"

const hasModule = ({ online, modules }: Host) => online && modules.some((m) => m.id === NPM_MODULE && m.enabled && m.available)

// The module is on every host, also where no Nginx Proxy Manager is deployed.
const notDeployed = (error: Error | null) => error instanceof ApiError && error.code === "not_found"

// useServers asks the online hosts which of them serve a name through Nginx Proxy
// Manager, null for none, and which of them could not say.
export function useServers(name: string | null): { serving: string[]; unasked: string[] } {
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const asked = name === null ? [] : (hosts.data?.hosts ?? []).filter(hasModule)
  const answers: UseQueryResult<ProxyHostList>[] = useQueries({
    queries: asked.map(({ id }) => ({ queryKey: npmKey(id, "proxyhost.list"), queryFn: () => readProxyHostList(id), retry: false })),
  })
  const namesOf = (is: (answer: UseQueryResult<ProxyHostList>) => boolean) => asked.filter((_, i) => is(answers[i]!)).map((h) => h.name)
  return {
    serving: namesOf(({ data, isError }) => !isError && data?.items.some((item) => item.enabled !== false && serves(item.domains, name!)) === true),
    unasked: namesOf(({ isError, error }) => isError && !notDeployed(error)),
  }
}
