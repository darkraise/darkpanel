import { useEffect, useSyncExternalStore } from "react"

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
