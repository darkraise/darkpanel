import { useEffect, useState } from "react"

// whole is the whole number typed, or null when it is not one from min to max.
export function whole(text: string, min: number, max: number): number | null {
  if (!/^\d+$/.test(text)) return null
  const n = Number(text)
  return n >= min && n <= max ? n : null
}

// lines are the lines typed, without the blank ones.
export const lines = (text: string) => text.split("\n").map((l) => l.trim()).filter((l) => l !== "")

// useSettled is value once it has held still for ms.
export function useSettled(value: string, ms: number): string {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const id = window.setTimeout(() => setSettled(value), ms)
    return () => window.clearTimeout(id)
  }, [value, ms])
  return settled
}
