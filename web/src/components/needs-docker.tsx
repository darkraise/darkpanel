import type { LucideIcon } from "lucide-react"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { InfoTip } from "@/components/visual/info-tip"

// NeedsDocker is the tab of a module that needs Docker while it is unavailable
// (UX-9). The agent's reason starts with the same words as the title when
// Docker is what is missing; any other reason, such as the host's policy file,
// is shown as it is.
export function NeedsDocker({ tab, icon: Icon, description, reason }: { tab: string; icon: LucideIcon; description: string; reason: string }) {
  const title = `Install Docker to use ${tab.toLowerCase()}`
  if (!reason.startsWith(title)) {
    return (
      <>
        <h2 className="sr-only">{tab}</h2>
        <EmptyState icon={<Icon aria-hidden />} title={`${tab} is unavailable on this host`} description={reason} />
      </>
    )
  }
  const why = reason.slice(title.length).replace(/^: /, "")
  return (
    <>
      <h2 className="sr-only">{tab}</h2>
      <EmptyState icon={<Icon aria-hidden />} title={title} description={description} action={why === "" ? undefined : <InfoTip label="Why Docker is unavailable">{why}</InfoTip>} />
    </>
  )
}
