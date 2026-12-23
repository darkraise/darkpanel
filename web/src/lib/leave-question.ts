import { useEffect, useEffectEvent } from "react"

// What the page asks that would lose something when it is left, if there is one.
let question: (() => void) | null = null
// Where that page stands in the history, and whether a step away from it is being undone.
let here: number | undefined
let returning = false

// The router counts the entries in their state.
const placeOf = (state: unknown) => (state as { idx?: number } | null)?.idx

// The browser calls its listeners in the order they came, and the router's shows the other
// page. This one is there first, because the router's adapter loads this file.
window.addEventListener("popstate", (e) => {
  if (question === null) return
  e.stopImmediatePropagation()
  returning = !returning
  if (!returning) return
  const there = placeOf(e.state)
  window.history.go(here === undefined || there === undefined || here === there ? 1 : here - there)
  question()
})

// asksToStay has the page ask that would lose something, and reports whether there is one.
export function asksToStay(): boolean {
  question?.()
  return question !== null
}

// useLeaveQuestion has the page call ask instead of being left, while active is set: by
// Back, and by the shell's search, which opens over a dialog too. Before a reload the
// browser asks by itself.
export function useLeaveQuestion(active: boolean, ask: () => void) {
  const asks = useEffectEvent(ask)
  useEffect(() => {
    if (!active) return
    const warn = (e: BeforeUnloadEvent) => e.preventDefault()
    here = placeOf(window.history.state)
    returning = false
    question = () => asks()
    window.addEventListener("beforeunload", warn)
    return () => {
      question = null
      window.removeEventListener("beforeunload", warn)
    }
  }, [active])
}
