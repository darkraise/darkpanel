import { useEffect, useEffectEvent } from "react"

// What the page asks that would lose something when it is left, if there is one. It is
// given the step that was held back, to take it after all.
type Ask = (leave: () => void) => void
let question: { ask: Ask; loses: () => boolean } | null = null
// Where that page stands in the history, and whether a step away from it is being undone.
let here: number | undefined
let returning = false

// The router counts the entries in their state.
const placeOf = (state: unknown) => (state as { idx?: number } | null)?.idx

// hold asks in place of taking a step, and reports whether there was somebody to ask.
function hold(step: () => void): boolean {
  if (question?.loses() !== true) return false
  question.ask(() => {
    question = null
    step()
  })
  return true
}

// The browser calls its listeners in the order they came, and the router's shows the other
// page. This one is there first, because the router's adapter loads this file.
window.addEventListener("popstate", (e) => {
  if (question?.loses() !== true) return
  e.stopImmediatePropagation()
  returning = !returning
  if (!returning) return
  const there = placeOf(e.state)
  const back = here === undefined || there === undefined || here === there ? 1 : here - there
  window.history.go(back)
  hold(() => window.history.go(-back))
})

// A link of the page leaves it as well. The router's own handler, which comes later, lets
// a click alone that was prevented.
document.addEventListener(
  "click",
  (e) => {
    const link = e.target instanceof Element ? e.target.closest("a") : null
    if (question?.loses() !== true || link === null || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    if (link.origin !== window.location.origin || link.target === "_blank" || link.hasAttribute("download")) return
    e.preventDefault()
    hold(() => link.click())
  },
  { capture: true },
)

// asksToStay has the page ask that would lose something before step, and reports whether
// there is one.
export const asksToStay = hold

// useLeaveQuestion has the page call ask instead of being left, while active is set: by
// Back, by a link, and by the shell's search, which opens over a dialog too. Before a
// reload the browser asks by itself. loses is asked at that moment, for a page that cannot
// say on each change whether something would be lost.
export function useLeaveQuestion(active: boolean, ask: Ask, loses: () => boolean = () => true) {
  const asks = useEffectEvent(ask)
  const wouldLose = useEffectEvent(loses)
  useEffect(() => {
    if (!active) return
    const warn = (e: BeforeUnloadEvent) => {
      if (wouldLose()) e.preventDefault()
    }
    here = placeOf(window.history.state)
    returning = false
    question = { ask: (leave) => asks(leave), loses: () => wouldLose() }
    window.addEventListener("beforeunload", warn)
    return () => {
      question = null
      window.removeEventListener("beforeunload", warn)
    }
  }, [active])
}
