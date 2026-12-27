import { useQuery } from "@tanstack/react-query"
import { Link } from "react-router"
import { HOSTS_QUERY_KEY, listHosts } from "@/api/client"
import { useCanOnHost } from "@/session/can"

// CopyPath is the folder of a restored copy. It leads to the files of the console, for
// who may open them on a host where that is on.
export function CopyPath({ hostId, path }: { hostId: string; path: string }) {
  const admin = useCanOnHost("admin")
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const files = hosts.data?.hosts.find((h) => h.id === hostId)?.modules.some((m) => m.id === "console" && m.enabled && m.available) === true
  if (!admin || !files) return path
  return (
    <Link to={`/hosts/${encodeURIComponent(hostId)}/console?path=${encodeURIComponent(path)}`} className="underline underline-offset-4">
      {path}
    </Link>
  )
}
