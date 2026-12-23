import { ReviewDialog } from "@/components/review-dialog"
import type { useAsk } from "./ask"

// MonitorDialogs shows what useAsk holds.
export function MonitorDialogs({ asked: { reviews } }: { asked: ReturnType<typeof useAsk> }) {
  return <ReviewDialog reviews={reviews} />
}
