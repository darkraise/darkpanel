import { CommandBlock } from "@/components/command-block"

// The default network stays in the list: a service that names networks is on
// those alone, and would no longer reach the others of its project.
const JOIN = `services:
  app:  # the name of your service
    networks: [default, darkpanel-data]

networks:
  darkpanel-data:
    external: true`

// JoinNetwork says what a container needs to reach an instance by its name.
export function JoinNetwork() {
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <p className="text-sm">A container reaches the instance only on the network darkpanel-data.</p>
      <CommandBlock label="Add to its Compose file" text={JOIN} />
    </div>
  )
}
