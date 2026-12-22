import { Route, Routes } from "react-router"
import { EmptyState } from "darkraise-ui/components/empty-state"
import type { ModuleRouteProps } from "@/modules/types"
import { BackupsPage } from "./backups-page"
import { SnapshotBrowser } from "./snapshot-browser"

// The backups module's pages under /hosts/:hostId/backups/.
export default function BackupsRoutes({ hostId }: ModuleRouteProps) {
  return (
    <Routes>
      <Route index element={<BackupsPage hostId={hostId} />} />
      <Route path="snapshots/:repo/:snapshot" element={<SnapshotBrowser hostId={hostId} />} />
      <Route path="*" element={<EmptyState title="Page not found" description="The backups module has no page at this address." />} />
    </Routes>
  )
}
