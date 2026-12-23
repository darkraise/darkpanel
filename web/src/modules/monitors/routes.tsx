import { Route, Routes } from "react-router"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { MonitorPage } from "./monitor-page"
import { MonitorsPage } from "./monitors-page"

// The monitors' pages under /monitors/, open to everybody: the controller answers
// each caller what they may see.
export default function MonitorsRoutes() {
  return (
    <Routes>
      <Route index element={<MonitorsPage />} />
      <Route path=":id" element={<MonitorPage />} />
      <Route path="*" element={<EmptyState title="Page not found" description="The monitors have no page at this address." />} />
    </Routes>
  )
}
