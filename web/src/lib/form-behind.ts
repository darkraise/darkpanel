import { useEffect, useEffectEvent, useSyncExternalStore } from "react"

let behind = 0
const told = new Set<() => void>()

function add(n: number) {
  behind += n
  for (const tell of told) tell()
}

function listen(tell: () => void) {
  told.add(tell)
  return () => {
    told.delete(tell)
  }
}

// useStandsBehind says that a filled form stays behind the review of its change, and
// comes back when that is closed.
export function useStandsBehind(hidden: boolean) {
  useEffect(() => {
    if (!hidden) return
    add(1)
    return () => add(-1)
  }, [hidden])
}

// useFormBehind tells whether such a form is there.
export const useFormBehind = () => useSyncExternalStore(listen, () => behind > 0)

let back: (() => void) | null = null

// useWayBack has the review that stands in front of a form say how to return to it, while
// there is something to return for: a change that was sent takes nothing back.
export function useWayBack(active: boolean, go: () => void) {
  const goes = useEffectEvent(go)
  useEffect(() => {
    if (!active) return
    const own = () => goes()
    back = own
    return () => {
      if (back === own) back = null
    }
  }, [active])
}

// wayBack returns from the review to the form behind it, or is null without one.
export const wayBack = () => back
