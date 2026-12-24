import { useEffect, useState } from "react"

// whole is the whole number typed, or null when it is not one from min to max.
export function whole(text: string, min: number, max: number): number | null {
  if (!/^\d+$/.test(text)) return null
  const n = Number(text)
  return n >= min && n <= max ? n : null
}

export const CONTROLLER_ADDRESS = /^(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9.-]+):[0-9]{1,5}$/
export const WRONG_ADDRESS = "Enter host:port, such as panel.example.com:7443."

// The controller takes any text with one @ in it and no spaces as an email address.
export const EMAIL = /^[^\s@]+@[^\s@]+$/
export const WRONG_EMAIL = "Enter an email address, such as noor@example.com."

// lines are the lines typed, without the blank ones.
export const lines = (text: string) => text.split("\n").map((l) => l.trim()).filter((l) => l !== "")

// severalLines tells whether a pasted or dropped text has more than one line. An
// input drops line breaks without a word; a last one is no loss.
export const severalLines = (data: DataTransfer) => /[\r\n]/.test(data.getData("text").replace(/\r?\n$/, ""))

// useSettled is value once it has held still for ms.
export function useSettled(value: string, ms: number): string {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const id = window.setTimeout(() => setSettled(value), ms)
    return () => window.clearTimeout(id)
  }, [value, ms])
  return settled
}
