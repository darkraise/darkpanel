import type { Change, Step } from "@/api/types"
import type { Status } from "@/components/visual/status"

// stateStatus covers the change, step and effect states.
export function stateStatus(state: string): Status {
  switch (state) {
    case "completed":
    case "confirmed":
    case "repaired":
    case "kept":
    case "applied":
    case "read":
    case "made":
    case "undone":
    case "accepted":
      return "ok"
    case "failed":
    case "needs_repair":
    case "interrupted":
    case "quarantined":
    case "unresolved":
      return "error"
    case "reverted":
    case "abandoned":
    case "pending":
    case "skipped":
    case "released":
      return "off"
    default:
      return "info"
  }
}

export function stateLabel(state: string): string {
  const words = state.replace(/_/g, " ")
  return words.charAt(0).toUpperCase() + words.slice(1)
}

// awaitsWord reports whether change is taken back unless somebody confirms it.
export function awaitsWord(change: Change): boolean {
  return (change.state === "pending" && change.revertDeadline !== null) || (change.class === "composite" && change.state === "awaiting_confirmation")
}

// lastStepDeadline is the revert deadline of a composite change: that of the
// child of its last step while that step is applied or confirming, else null.
export function lastStepDeadline(steps: Step[] | undefined): string | null {
  if (steps === undefined || steps.length === 0) return null
  const last = steps.reduce((a, b) => (b.ordinal > a.ordinal ? b : a))
  return last.state === "applied" || last.state === "confirming" ? last.childDeadline : null
}
