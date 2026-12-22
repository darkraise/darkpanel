import { Children, type ReactNode } from "react"

// isBlank tells whether node shows nothing: a page passes false, an empty text or an
// empty list where it has nothing to say, not only null. What a component renders is
// not known, so one is never blank.
export const isBlank = (node: ReactNode) => Children.toArray(node).every((child) => child === "")
