import { Route, Routes } from "react-router"
import { EmptyState } from "darkraise-ui/components/empty-state"
import type { ModuleRouteProps } from "@/modules/types"
import { DatabasesPage } from "./databases-page"

// The databases module's pages under /hosts/:hostId/databases/.
export default function DatabasesRoutes({ hostId }: ModuleRouteProps) {
  return (
    <Routes>
      {/* The host page keeps this element mounted when the host changes; the key drops the previous host's dialogs,
          pending changes and any password still shown for it. */}
      <Route index element={<DatabasesPage key={hostId} hostId={hostId} />} />
      <Route path="*" element={<EmptyState title="Page not found" description="The databases module has no page at this address." />} />
    </Routes>
  )
}
