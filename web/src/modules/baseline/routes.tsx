import { Route, Routes } from "react-router"
import { EmptyState } from "darkraise-ui/components/empty-state"
import type { ModuleRouteProps } from "@/modules/types"
import { ReportPage } from "./report-page"

// The security check's pages under /hosts/:hostId/baseline/.
export default function BaselineRoutes({ hostId }: ModuleRouteProps) {
  return (
    <Routes>
      {/* The key drops the previous host's sheet and pending changes. */}
      <Route index element={<ReportPage key={hostId} hostId={hostId} />} />
      <Route path="*" element={<EmptyState title="Page not found" description="The security check has no page at this address." />} />
    </Routes>
  )
}
