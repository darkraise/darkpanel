import { useEffect, useRef } from "react"

// useFirstField gives the focus to the first field of a dialog that opened before it had
// one, unless somebody has moved it since.
export function useFirstField(id: string, there: boolean) {
  const first = useRef<Element | null>(null)
  // The dialog, once it is there, puts the focus on its first button.
  useEffect(() => {
    const timer = window.setTimeout(() => {
      first.current = document.activeElement
    })
    return () => window.clearTimeout(timer)
  }, [])
  useEffect(() => {
    if (there && document.activeElement === first.current) document.getElementById(id)?.focus()
  }, [id, there])
}
