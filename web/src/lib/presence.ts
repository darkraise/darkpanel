// A session ends an hour after its last use. Pages read again by themselves, which must
// not count as use, and typing in a terminal sends no request of its own, which must.

export const UNATTENDED_HEADER = "X-Darkpanel-Unattended"

const PRESENT_MS = 60_000
const REPORT_MS = 300_000
const USES = ["pointerdown", "keydown", "wheel", "touchmove"] as const

let usedAt = Date.now()
let reportedAt = Date.now()

// presenceHeader marks a request that is sent while nobody has used the page for a minute.
export function presenceHeader(): Record<string, string> {
  const now = Date.now()
  if (now - usedAt >= PRESENT_MS) return { [UNATTENDED_HEADER]: "1" }
  reportedAt = now
  return {}
}

// watchPresence hears each use of the page and calls report on one that no request has
// told the controller of for five minutes. The returned function ends it.
export function watchPresence(report: () => void): () => void {
  const onUse = () => {
    usedAt = Date.now()
    if (usedAt - reportedAt < REPORT_MS) return
    reportedAt = usedAt
    report()
  }
  for (const use of USES) window.addEventListener(use, onUse, { capture: true, passive: true })
  return () => {
    for (const use of USES) window.removeEventListener(use, onUse, { capture: true })
  }
}
