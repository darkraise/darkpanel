import { Link } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { readResource } from "@/api/client"
import { FIREWALL_MODULE, dockerQueryKey, type DockerStatus } from "./types"

// PinOutcome says, after a change that was to keep Docker on iptables, when it could not:
// the change goes ahead without the setting, and only its plan on the host said why.
export function PinOutcome({ hostId }: { hostId: string }) {
  const read = useQuery({
    queryKey: dockerQueryKey(hostId),
    queryFn: () => readResource<DockerStatus>(hostId, FIREWALL_MODULE, "docker"),
    refetchOnMount: "always",
  })
  // What was read before the change says nothing about it.
  if (!read.isFetchedAfterMount) return null
  const { pin, pinBlocked } = read.data?.backend ?? {}
  if (!read.isError && pin !== "blocked" && pin !== "unset") return null
  return (
    <Alert variant="warning" role="status">
      <AlertDescription className="flex flex-col items-start gap-2">
        <p className="wrap-anywhere">
          {read.isError
            ? "Whether Docker is kept on iptables could not be read."
            : pin === "blocked"
              ? `Docker is not kept on iptables: ${pinBlocked}.`
              : "Docker is not kept on iptables."}
        </p>
        <Link to={`/hosts/${encodeURIComponent(hostId)}/firewall`} className="font-medium underline underline-offset-4">
          Open the firewall
        </Link>
      </AlertDescription>
    </Alert>
  )
}
