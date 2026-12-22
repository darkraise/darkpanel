import { useMutation, useQueryClient } from "@tanstack/react-query"
import { fetchStack, stacksKey } from "./stacks"

// useFirstFetch fetches a stack for a dialog that waits until its repository
// was read; onFetched is then given the branch head, unless the dialog is gone.
export function useFirstFetch(hostId: string, name: string, onFetched: (head: string) => void) {
  const client = useQueryClient()
  const fetch = useMutation({
    mutationFn: () => fetchStack(hostId, name),
    onSettled: () => void client.invalidateQueries({ queryKey: stacksKey(hostId) }),
  })
  function start() {
    if (fetch.isPending) return
    fetch.mutate(undefined, {
      onSuccess: ({ result, head }) => {
        if (result === "ok") onFetched(head)
      },
    })
  }
  return { fetch, start }
}

export type FirstFetch = ReturnType<typeof useFirstFetch>
