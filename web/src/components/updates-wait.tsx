import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import type { Host } from "@/api/types"

// UpdatesWait says that no update window on the host is used while its Docker
// module is off: that module's daily check starts the updates, those of
// database instances and stacks too.
export function UpdatesWait({ host }: { host: Host | undefined }) {
  if (host?.modules.some((m) => m.id === "docker" && !m.enabled) !== true) return null
  return (
    <Alert variant="warning">
      <AlertTitle as="h3">Automatic image updates wait: the Docker module is off</AlertTitle>
      <AlertDescription>That module&apos;s daily check finds the new images and starts the updates.</AlertDescription>
    </Alert>
  )
}
