import { Route, Routes } from "react-router"
import { PageNotFound } from "@/components/page-not-found"
import { ServerPage } from "./server-page"
import { ServersPage } from "./servers-page"

export default function HeadscaleGlobal() {
  return (
    <Routes>
      <Route index element={<ServersPage />} />
      <Route path=":hostId/:page?" element={<ServerPage />} />
      <Route path="*" element={<PageNotFound />} />
    </Routes>
  )
}
