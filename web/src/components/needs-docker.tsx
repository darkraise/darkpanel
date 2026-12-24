import type { LucideIcon } from "lucide-react"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { InfoTip } from "@/components/visual/info-tip"
import { CommandBlock } from "./command-block"

// NeedsDocker is the tab of a module that needs Docker while it is unavailable
// (UX-9). The agent's reason starts with the same words as the title when
// Docker or its Compose plugin is what is missing; any other reason, such as
// the host's policy file, is shown as it is.
export function NeedsDocker({ tab, icon: Icon, description, reason }: { tab: string; icon: LucideIcon; description: string; reason: string }) {
  const title = ["Docker", "the Docker Compose plugin"].map((what) => `Install ${what} to use ${tab.toLowerCase()}`).find((t) => reason.startsWith(t))
  if (title === undefined) {
    return (
      <>
        <h2 className="sr-only">{tab}</h2>
        <EmptyState icon={<Icon aria-hidden />} title={`${tab} is unavailable on this host`} description={reason} />
      </>
    )
  }
  const [why = "", command] = reason.slice(title.length).replace(/^: /, "").split(". Run on the host: ")
  return (
    <>
      <h2 className="sr-only">{tab}</h2>
      <EmptyState
        icon={<Icon aria-hidden />}
        title={title}
        description={command === undefined ? description : `${why}.`}
        action={command !== undefined ? <CommandBlock label="Run on the host" text={command} /> : why === "" ? undefined : <InfoTip label="Why Docker is unavailable">{why}</InfoTip>}
      />
    </>
  )
}
