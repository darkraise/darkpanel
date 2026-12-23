import { Route, Routes } from "react-router"
import { EmptyState } from "darkraise-ui/components/empty-state"
import type { ModuleRouteProps } from "@/modules/types"
import { HostTab } from "./host-tab"

// The wireguard module's pages under /hosts/:hostId/wireguard/.
export default function WireguardRoutes({ hostId }: ModuleRouteProps) {
  return (
    <Routes>
      <Route index element={<HostTab key={hostId} hostId={hostId} />} />
      <Route path="*" element={<EmptyState title="Page not found" description="The wireguard module has no page at this address." />} />
    </Routes>
  )
}
