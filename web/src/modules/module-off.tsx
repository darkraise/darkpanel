import { useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { toast } from "darkraise-ui/components/sonner"
import { HOSTS_QUERY_KEY } from "@/api/client"
import type { Host } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { Empty } from "@/components/visual/empty"
import { SectionHeader } from "@/components/visual/section-header"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { applied } from "@/lib/users"
import { useCanOnHost } from "@/session/can"
import type { ModuleEntry } from "./types"

type Switchable = ModuleEntry & { off: NonNullable<ModuleEntry["off"]> }

// ModuleOff is the tab of a module turned off on the host (UX-12): what
// turning it on allows and, for admins, Enable through core.module.enable. ended says
// what of the page that was open here ended with it.
export function ModuleOff({ host, entry, ended = null }: { host: Host; entry: Switchable; ended?: string | null }) {
  const admin = useCanOnHost("admin")
  const client = useQueryClient()
  const [enabling, setEnabling] = useState(false)
  return (
    <div className="flex flex-col gap-6" data-testid="state-off">
      <SectionHeader icon={entry.icon} title={entry.label} status={{ status: "off", label: "Off" }} />
      {ended !== null && (
        <Alert variant="warning" role="alert">
          <AlertDescription>{ended}</AlertDescription>
        </Alert>
      )}
      <Empty icon={entry.icon} title="Off on this host" description={entry.off.allows} action={admin ? <Button {...{ [FALLBACK_FOCUS]: "" }} onClick={() => setEnabling(true)}>Enable</Button> : undefined} />
      {enabling && (
        <ChangeDialog
          open
          onOpenChange={(next) => (next ? undefined : setEnabling(false))}
          title={`Enable ${entry.label} on ${host.name}`}
          target={{ name: "core.module.enable", version: 1 }}
          input={{ hostId: host.id, moduleId: entry.id }}
          onApplied={(change) => {
            if (applied(change)) void client.invalidateQueries({ queryKey: HOSTS_QUERY_KEY })
          }}
        />
      )}
    </div>
  )
}

// TurnOff stands below the pages of such a module while on is set. It stays in its place
// once the module is off, so that its dialog tells how the change ended.
export function TurnOff({ host, entry, on }: { host: Host; entry: Switchable; on: boolean }) {
  const client = useQueryClient()
  const [asked, setAsked] = useState(false)
  useFocusFallback(asked)
  return (
    <>
      {on && (
        <div className="mt-6 flex justify-end">
          <Button variant="outline" size="sm" onClick={() => setAsked(true)}>{`Turn off ${entry.label}`}</Button>
        </div>
      )}
      {asked && (
        <ChangeDialog
          open
          onOpenChange={(next) => (next ? undefined : setAsked(false))}
          title={`Turn off ${entry.label} on ${host.name}`}
          note={entry.off.stops}
          target={{ name: "core.module.disable", version: 1 }}
          input={{ hostId: host.id, moduleId: entry.id }}
          onApplied={(change) => {
            if (!applied(change)) return
            void client.invalidateQueries({ queryKey: HOSTS_QUERY_KEY })
            toast.success(`${entry.label} turned off`)
          }}
        />
      )}
    </>
  )
}
