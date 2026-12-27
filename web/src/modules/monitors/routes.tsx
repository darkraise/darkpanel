import { Route, Routes } from "react-router"
import { PageNotFound } from "@/components/page-not-found"
import { MonitorPage } from "./monitor-page"
import { MonitorsPage } from "./monitors-page"

// The monitors' pages under /monitors/, open to everybody: the controller answers
// each caller what they may see.
export default function MonitorsRoutes() {
  return (
    <Routes>
      <Route index element={<MonitorsPage />} />
      <Route path=":id" element={<MonitorPage />} />
      <Route path="*" element={<PageNotFound to="/monitors" label="Go to Monitors" />} />
    </Routes>
  )
}
