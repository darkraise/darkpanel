import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { listSteps, stepsQueryKey } from "@/api/client"
import { Confirmation } from "@/components/change-confirmation"
import { Stepper } from "@/components/visual/stepper"
import { lastStepDeadline } from "@/lib/change-state"
import { latestInstallKey, useLatestInstall } from "./install-lookup"
import { installSteps } from "./install-steps"

// PendingDockerInstall keeps an install's confirmation window on the Docker
// page: once the packages are in, the module turns available and the page
// shows Docker instead of the install panel while the firewall step still
// awaits Keep or Revert.
export function PendingDockerInstall({ hostId }: { hostId: string }) {
  const client = useQueryClient()
  const latest = useLatestInstall(hostId, true)
  const awaiting = latest.data?.state === "awaiting_confirmation" ? latest.data : undefined
  const steps = useQuery({
    queryKey: stepsQueryKey(awaiting?.id ?? ""),
    queryFn: () => listSteps(awaiting?.id ?? ""),
    enabled: awaiting !== undefined,
  })
  if (awaiting === undefined) return null
  return (
    <Alert variant="warning" role="region" aria-label="Docker install awaiting confirmation" data-testid="state-pendingInstall" className="mb-4">
      <AlertTitle as="h2">Keep the Docker install?</AlertTitle>
      <AlertDescription className="flex flex-col gap-3">
        <Stepper steps={installSteps(true)} current="confirm" />
        <Confirmation
          changeId={awaiting.id}
          deadline={lastStepDeadline(steps.data)}
          onDecided={() => void client.invalidateQueries({ queryKey: latestInstallKey(hostId) })}
        />
      </AlertDescription>
    </Alert>
  )
}
