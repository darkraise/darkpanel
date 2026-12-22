import { Database } from "lucide-react"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { InfoTip } from "@/components/visual/info-tip"

const TITLE = "Install Docker to use databases"

// DockerMissing is the Databases tab of a host whose Docker does not answer
// (UX-9). The agent's reason starts with the same words as the title.
export function DockerMissing({ reason }: { reason: string }) {
  const why = reason.replace(TITLE, "").replace(/^: /, "")
  return (
    <>
      <h2 className="sr-only">Databases</h2>
      <EmptyState
        icon={<Database aria-hidden />}
        title={TITLE}
        description="Database instances run as containers on this host."
        action={why === "" ? undefined : <InfoTip label="Why Docker is unavailable">{why}</InfoTip>}
      />
    </>
  )
}
