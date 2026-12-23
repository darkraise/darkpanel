import { Link } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { HOSTS_QUERY_KEY, listHosts } from "@/api/client"
import type { ChangeError } from "@/api/types"
import { canOnHost } from "@/session/can"
import { useSession } from "@/session/use-session"

export interface RegistryHelpProps {
  // What a change failed with, and on which host.
  error: Pick<ChangeError, "code" | "cause">
  hostId: string | null | undefined
  // Called when the link is followed, which may lead to another tab of the same page.
  onFollow?: () => void
}

// RegistryHelp leads an admin from a change that failed because a registry kept an image
// back to the sign-ins of the host. Nobody can change those while its Docker module is off.
export function RegistryHelp({ error, hostId, onFollow }: RegistryHelpProps) {
  const { session } = useSession()
  const refused = (error.cause || error.code) === "docker.registry_refused"
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts, enabled: refused })
  const host = refused ? hosts.data?.hosts.find((h) => h.id === hostId) : undefined
  if (host === undefined || !canOnHost(host, "admin", session) || !host.modules.some((m) => m.id === "docker" && m.enabled)) return null
  return (
    <Link to={`/hosts/${encodeURIComponent(host.id)}/docker?tab=registries`} onClick={onFollow} className="self-start text-sm underline underline-offset-4">
      Registry sign-ins
    </Link>
  )
}
