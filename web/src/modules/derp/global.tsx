import { Route, Routes } from "react-router"
import { PageNotFound } from "@/components/page-not-found"
import { usePageTitle } from "@/lib/page-title"
import { DerpPage } from "./derp-page"

export default function DerpGlobal() {
  usePageTitle("DERP")
  return (
    <Routes>
      <Route index element={<DerpPage />} />
      <Route path="*" element={<PageNotFound />} />
    </Routes>
  )
}
