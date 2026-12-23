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
