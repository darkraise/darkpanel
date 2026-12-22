import { Route, Routes } from "react-router"
import { EmptyState } from "darkraise-ui/components/empty-state"
import type { ModuleRouteProps } from "@/modules/types"
import { BackupsPage } from "./backups-page"
import { SnapshotBrowser } from "./snapshot-browser"

// The backups module's pages under /hosts/:hostId/backups/.
export default function BackupsRoutes({ hostId }: ModuleRouteProps) {
  return (
    <Routes>
      {/* The host page keeps this element mounted when the host changes; the key drops the previous host's dialogs,
          pending changes and any recovery kit still being revealed for it. */}
      <Route index element={<BackupsPage key={hostId} hostId={hostId} />} />
      <Route path="snapshots/:repo/:snapshot" element={<SnapshotBrowser key={hostId} hostId={hostId} />} />
      <Route path="*" element={<EmptyState title="Page not found" description="The backups module has no page at this address." />} />
    </Routes>
  )
}
