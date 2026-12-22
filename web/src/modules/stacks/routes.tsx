import { Route, Routes } from "react-router"
import { EmptyState } from "darkraise-ui/components/empty-state"
import type { ModuleRouteProps } from "@/modules/types"
import { StacksPage } from "./stacks-page"

// The stacks module's pages under /hosts/:hostId/stacks/.
export default function StacksRoutes({ hostId }: ModuleRouteProps) {
  return (
    <Routes>
      {/* The host page keeps this element mounted when the host changes; the key drops the previous host's dialogs and
          pending changes. */}
      <Route index element={<StacksPage key={hostId} hostId={hostId} />} />
      <Route path="*" element={<EmptyState title="Page not found" description="The stacks module has no page at this address." />} />
    </Routes>
  )
}
