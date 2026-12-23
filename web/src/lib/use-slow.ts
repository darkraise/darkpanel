import { useEffect, useState } from "react"

// How long something takes before the page says what it waits for.
const SLOW_MS = 3000

// useSlow says that on has held for a while.
export function useSlow(on: boolean): boolean {
  const [slow, setSlow] = useState(false)
  useEffect(() => {
    if (!on) return
    const id = window.setTimeout(() => setSlow(true), SLOW_MS)
    return () => {
      window.clearTimeout(id)
      setSlow(false)
    }
  }, [on])
  return on && slow
}
