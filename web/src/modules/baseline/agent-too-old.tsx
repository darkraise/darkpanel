import { Link } from "react-router"
import { ShieldCheck } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import type { Host } from "@/api/types"
import { Empty } from "@/components/visual/empty"

// AgentTooOld stands in place of the tab on a host whose agent does not know the
// module.
export function AgentTooOld({ host }: { host: Host }) {
  return (
    <Empty
      icon={ShieldCheck}
      title="This host's agent is too old for the security check"
      action={
        <Button asChild>
          <Link to={`/hosts/${encodeURIComponent(host.id)}`}>Open the overview</Link>
        </Button>
      }
    />
  )
}
