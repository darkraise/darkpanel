import { skipToken, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query"

// Draft is a policy as it is typed, and the hash of the text that it started from.
export interface Draft {
  base: string
  text: string
}

const DRAFTS = "headscale-draft"
const draftKey = (hostId: string) => [DRAFTS, hostId] as const

export const draftOf = (client: QueryClient, hostId: string) => client.getQueryData<Draft | null>(draftKey(hostId)) ?? null

const guarded = new WeakSet<QueryClient>()

// guard has the browser ask before it closes or reloads the page while a policy is typed,
// whichever page is shown then.
function guard(client: QueryClient) {
  if (guarded.has(client)) return
  guarded.add(client)
  window.addEventListener("beforeunload", (e) => {
    if (client.getQueriesData<Draft | null>({ queryKey: [DRAFTS] }).some(([, draft]) => draft !== null && draft !== undefined)) e.preventDefault()
  })
}

// useDraft holds the policy that is typed for the server of a host. It lies beside what was
// read, so that it outlasts a look at other pages and goes when the session ends.
export function useDraft(hostId: string): [draft: Draft | null, setDraft: (draft: Draft | null) => void] {
  const client = useQueryClient()
  const { data } = useQuery<Draft | null>({ queryKey: draftKey(hostId), queryFn: skipToken, initialData: null, gcTime: Infinity })
  return [
    data ?? null,
    (next) => {
      guard(client)
      client.setQueryData<Draft | null>(draftKey(hostId), next)
    },
  ]
}
