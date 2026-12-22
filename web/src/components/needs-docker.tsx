import type { LucideIcon } from "lucide-react"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { InfoTip } from "@/components/visual/info-tip"

// NeedsDocker is a module's tab on a host whose Docker does not answer
// (UX-9). The agent's reason starts with the same words as the title.
export function NeedsDocker({ tab, icon: Icon, description, reason }: { tab: string; icon: LucideIcon; description: string; reason: string }) {
  const title = `Install Docker to use ${tab.toLowerCase()}`
  const why = reason.replace(title, "").replace(/^: /, "")
  return (
    <>
      <h2 className="sr-only">{tab}</h2>
      <EmptyState icon={<Icon aria-hidden />} title={title} description={description} action={why === "" ? undefined : <InfoTip label="Why Docker is unavailable">{why}</InfoTip>} />
    </>
  )
}
