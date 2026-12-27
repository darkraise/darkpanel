import { useQuery } from "@tanstack/react-query"
import { Link } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { Boxes } from "lucide-react"
import { HOSTS_QUERY_KEY, listHosts } from "@/api/client"
import { Empty } from "@/components/visual/empty"
import { useCanOnHost } from "@/session/can"

// NoneYet is the list of a host without containers or projects. No action of
// the Docker module makes one; a stack does, on a host whose Stacks module is
// on, and only an admin may add one.
export function NoneYet({ hostId, title }: { hostId: string; title: string }) {
  const admin = useCanOnHost("admin")
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const stacks = hosts.data?.hosts.find((h) => h.id === hostId)?.modules.some((m) => m.id === "stacks" && m.enabled) === true
  if (!admin || !stacks) return <Empty icon={Boxes} title={title} />
  return (
    <Empty
      icon={Boxes}
      title={title}
      description="A stack deploys a Compose project from a Git repository."
      action={
        <Button asChild variant="outline">
          <Link to={`/hosts/${hostId}/stacks`}>Go to Stacks</Link>
        </Button>
      }
    />
  )
}
