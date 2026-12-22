import { Database } from "lucide-react"
import { NeedsDocker } from "@/components/needs-docker"

export function DockerMissing({ reason }: { reason: string }) {
  return <NeedsDocker tab="Databases" icon={Database} description="Database instances run as containers on this host." reason={reason} />
}
