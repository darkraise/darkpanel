import { useEffect, useEffectEvent, useRef } from "react"
import { useQuery } from "@tanstack/react-query"
import { ApiError, changeInProgress, changeQueryKey, getChange, request } from "@/api/client"
import type { Change } from "@/api/types"

// takeChangeOutput takes the full output of a completed change, secrets
// included, which the controller gives once and only to the caller that applied
// it. It answers null when the output was taken before.
export async function takeChangeOutput<T>(changeId: string): Promise<T | null> {
  try {
    const answer = await request<{ value: T }>("POST", `/api/v1/changes/${encodeURIComponent(changeId)}/output`)
    return answer.value
  } catch (err) {
    if (err instanceof ApiError && err.status === 404) return null
    throw err
  }
}

// useChangeEnd follows the change id, null for none, and calls onEnd once when
// it has ended. It does not depend on the ChangeDialog that applied the change,
// so an output shown once is not lost when that dialog is closed early.
export function useChangeEnd(id: string | null, onEnd: (change: Change) => void) {
  const { data } = useQuery({ queryKey: changeQueryKey(id ?? ""), queryFn: () => getChange(id ?? ""), enabled: id !== null })
  const told = useRef<string | null>(null)
  const tell = useEffectEvent(onEnd)
  useEffect(() => {
    if (id === null || data === undefined || changeInProgress(data) || told.current === id) return
    told.current = id
    tell(data)
  }, [id, data])
}
