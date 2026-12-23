import { useState } from "react"
import { when } from "./wireguard"

// AsOf says how old the state that a page shows is.
export function AsOf({ at }: { at: string | null }) {
  return at === null ? null : <span className="text-sm text-muted-foreground">{`As of ${when(at)}`}</span>
}

// News reads out what became of the lines since the last reading, in one message.
export function News({ lines }: { lines: string[] }) {
  const [last, setLast] = useState({ lines, news: "" })
  if (lines.join("\n") !== last.lines.join("\n")) setLast({ lines, news: lines.filter((l) => !last.lines.includes(l)).join(". ") })
  return (
    <p role="status" className="sr-only">
      {last.news}
    </p>
  )
}
