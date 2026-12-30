import { createContext } from "react"

// WhenOff takes from a module's page what to say above the off state that takes its
// place, should the module be turned off now: what of the page that ended. Null says
// nothing. What was said last still holds once the page is gone.
export const WhenOff = createContext<(text: string | null) => void>(() => undefined)
