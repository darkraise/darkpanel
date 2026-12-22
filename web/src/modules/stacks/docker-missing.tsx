import { Layers } from "lucide-react"
import { NeedsDocker } from "@/components/needs-docker"

export function DockerMissing({ reason }: { reason: string }) {
  return <NeedsDocker tab="Stacks" icon={Layers} description="Stacks run as Compose projects on this host." reason={reason} />
}
