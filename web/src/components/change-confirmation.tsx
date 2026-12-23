import { useEffect, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { Clock } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { changeQueryKey, confirmChange, errorMessage, revertChange, stepsQueryKey } from "@/api/client"
import { BusyButton } from "@/components/busy-button"
import { useHandOver } from "@/lib/return-focus"
import { Can } from "@/session/can"

function useClock(running: boolean): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!running) return
    const timer = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [running])
  return now
}

function mmss(seconds: number): string {
  const s = Math.max(0, Math.round(seconds))
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`
}

interface ConfirmationProps {
  changeId: string
  deadline: string | null
  keepLabel?: string
  onDecided: (kept: boolean) => void
}

// Confirmation is the window of a change that waits for somebody's word: the time
// left, and the buttons that keep it and take it back.
export function Confirmation({ changeId, deadline, keepLabel = "Keep", onDecided }: ConfirmationProps) {
  const client = useQueryClient()
  const now = useClock(deadline !== null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  // Keep and Revert end the window, and with it go both buttons.
  const root = useRef<HTMLDivElement>(null)
  useHandOver(root)
  async function decide(keep: boolean) {
    if (busy) return
    setBusy(true)
    setError(null)
    try {
      const next = await (keep ? confirmChange(changeId) : revertChange(changeId))
      client.setQueryData(changeQueryKey(changeId), next)
      void client.invalidateQueries({ queryKey: stepsQueryKey(changeId) })
      onDecided(keep)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div ref={root} className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-3">
        {deadline !== null && (
          <span role="timer" aria-live="off" className="flex items-center gap-1 text-sm">
            <Clock aria-hidden className="size-4" />
            Reverts in <span className="font-mono tabular-nums">{mmss((Date.parse(deadline) - now) / 1000)}</span>
          </span>
        )}
        <Can need="operate">
          <BusyButton busy={busy} onClick={() => void decide(true)}>
            {keepLabel}
          </BusyButton>
          <Button variant="outline" aria-disabled={busy} onClick={() => void decide(false)}>
            Revert
          </Button>
        </Can>
      </div>
      {error !== null && (
        <Alert variant="destructive" role="alert">
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      )}
    </div>
  )
}
