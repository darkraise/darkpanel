import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "darkraise-ui/components/sonner"
import { errorMessage, readAction } from "@/api/client"
import { checkSummary, type ImageUpdates } from "./image-updates"
import { DOCKER_ACTION_VERSION, dockerKey } from "./types"

const REFRESH_MS = 60_000
// While images wait for a check that the controller starts within seconds.
const DUE_REFRESH_MS = 5_000

// useImageUpdates reads a host's last image check and runs a new one. It
// belongs to the page, not to a tab of it, so a check outlasts a change of tab.
export function useImageUpdates(hostId: string) {
  const client = useQueryClient()
  const queryKey = dockerKey(hostId, "updates")
  const query = useQuery({
    queryKey,
    queryFn: () => readAction<ImageUpdates>("docker.images.updates", DOCKER_ACTION_VERSION, {}, hostId),
    refetchInterval: (q) => (q.state.data?.retryDue === true ? DUE_REFRESH_MS : REFRESH_MS),
  })
  const check = useMutation({
    mutationFn: () => readAction<ImageUpdates>("docker.images.check", DOCKER_ACTION_VERSION, { force: true }, hostId),
    onSuccess: (found) => client.setQueryData(queryKey, found),
    // A failed check keeps the answers it got.
    onError: () => void client.invalidateQueries({ queryKey }),
  })
  return {
    data: query.data,
    read: query,
    checking: check.isPending,
    check: () => {
      if (check.isPending) return
      // Told only while the page is there: another host's says nothing of it.
      check.mutate(undefined, {
        onSuccess: (found) => toast("Images checked", { description: checkSummary(found) }),
        onError: (err) => toast.error("Couldn't check the images", { description: errorMessage(err) }),
      })
    },
  }
}

export type ImageUpdatesView = ReturnType<typeof useImageUpdates>
