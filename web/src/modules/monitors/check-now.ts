import { useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { errorMessage, MONITORS_QUERY_KEY, readAction } from "@/api/client"
import { checkedText, detailsKey, LIST_KEY } from "./monitors"
import type { Checked, Monitor, MonitorDetails, MonitorList } from "./types"

// useCheckNow checks monitors at once. checking holds the ids of those on their
// way, and said is the last result in words, for a live region.
export function useCheckNow() {
  const client = useQueryClient()
  const [checking, setChecking] = useState<string[]>([])
  const [said, setSaid] = useState("")

  // The lists show the result before they are read again.
  function put(monitor: Monitor) {
    client.setQueryData<MonitorList>(LIST_KEY, (old) => old && { ...old, monitors: old.monitors.map((m) => (m.id === monitor.id ? monitor : m)) })
    client.setQueryData<MonitorDetails>(detailsKey(monitor.id), (old) => old && { ...old, monitor })
  }

  async function check({ id, name }: Monitor) {
    if (checking.includes(id)) return
    setChecking((all) => [...all, id])
    // A text that stays the same would not be read out again.
    setSaid("")
    try {
      const { results } = await readAction<{ results: Checked[] }>("monitors.monitor.check", 1, { ids: [id] })
      for (const result of results) {
        put(result.monitor)
        setSaid(checkedText(result))
      }
    } catch (err) {
      setSaid(`${name} could not be checked: ${errorMessage(err)}`)
    }
    setChecking((all) => all.filter((other) => other !== id))
    void client.invalidateQueries({ queryKey: MONITORS_QUERY_KEY })
  }

  return { checking, said, check }
}
