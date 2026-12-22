import { Route, Routes } from "react-router"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { PendingDockerInstall } from "@/modules/system/install-confirmation"
import type { ModuleRouteProps } from "@/modules/types"
import { ContainerPage } from "./container-page"
import { DockerPage } from "./docker-page"

// The Docker module's pages under /hosts/:hostId/docker/.
export default function DockerRoutes({ hostId }: ModuleRouteProps) {
  return (
    <>
      <PendingDockerInstall hostId={hostId} />
      <Routes>
      {/* The host page keeps this element mounted when the host changes; the key drops the previous host's dialogs and
          pending changes. */}
      <Route index element={<DockerPage key={hostId} hostId={hostId} />} />
      <Route path="containers/:containerId" element={<ContainerPage hostId={hostId} />} />
      <Route path="*" element={<EmptyState title="Page not found" description="The Docker module has no page at this address." />} />
      </Routes>
    </>
  )
}
