import { useEffect, useRef } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "darkraise-ui/components/sonner"
import { errorMessage, readAction } from "@/api/client"
import { BASELINE_QUERY_KEY, changesText } from "./baseline"
import type { Report } from "./types"

const IDLE_REFRESH_MS = 60_000
const CHECKING_REFRESH_MS = 2000

// useReport reads the last check of a host and asks for a new one, which it follows
// to its end.
export function useReport(hostId: string) {
  const client = useQueryClient()
  const queryKey = [...BASELINE_QUERY_KEY, "report", hostId]
  const read = useQuery({
    queryKey,
    queryFn: () => readAction<Report>("baseline.report.get", 1, { hostId }),
    refetchInterval: (q) => (q.state.data === undefined || q.state.data.checking === "" ? IDLE_REFRESH_MS : CHECKING_REFRESH_MS),
  })
  const report = read.data

  // The last report before the end of the check that was asked for here, null while
  // there is none. What an admin decides meanwhile is then in it already.
  const before = useRef<Report | null>(null)
  useEffect(() => {
    const was = before.current
    if (was === null || report === undefined || report === was) return
    before.current = report.checking === "" ? null : report
    if (report.checking !== "") return
    if (report.checkedAt !== was.checkedAt) toast("Check finished", { description: changesText(was, report) })
    // The page says itself that a check failed, and that a host is not checked any
    // more. Else the check has left nothing: the controller stopped in the middle.
    else if (report.failed?.at === was.failed?.at && report.state === was.state) {
      toast.error("The check did not finish", { description: "It was cut off, for example by a restart of Darkpanel. Press Check now again." })
    }
  }, [report])

  const ask = useMutation({
    mutationFn: () => readAction<{ state: "started" | "running" | "recent" }>("baseline.report.check", 1, { hostId }),
    onSuccess: ({ state }) => {
      if (state !== "recent") before.current = client.getQueryData<Report>(queryKey) ?? null
      // Awaited, so that it is busy until the report says that a check waits or runs.
      // A report that was on its way before says nothing of it, and is dropped.
      return client.invalidateQueries({ queryKey })
    },
  })

  function check() {
    // Told only while the page is there: another host's says nothing of it.
    ask.mutate(undefined, {
      onSuccess: ({ state }) => {
        if (state === "recent") toast("Checked just now")
      },
      onError: (err) => toast.error("Couldn't start the check", { description: errorMessage(err) }),
    })
  }

  return { read, asking: ask.isPending, check }
}
