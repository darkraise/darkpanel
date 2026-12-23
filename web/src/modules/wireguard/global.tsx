import { Route, Routes } from "react-router"
import { PageNotFound } from "@/components/page-not-found"
import { NetworkPage } from "./network-page"
import { NetworksPage } from "./networks-page"

export default function WireguardGlobal() {
  return (
    <Routes>
      <Route index element={<NetworksPage />} />
      <Route path=":network" element={<NetworkPage />} />
      <Route path="*" element={<PageNotFound />} />
    </Routes>
  )
}
