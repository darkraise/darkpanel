import { Route, Routes, useParams } from "react-router"
import { PageNotFound } from "@/components/page-not-found"
import { ZonePage } from "./zone-page"
import { ZonesPage } from "./zones-page"

function ZoneOfAddress() {
  const { zone = "" } = useParams()
  return <ZonePage key={zone} id={zone} />
}

// DnsPages are the pages below /cloudflare/dns.
export default function DnsPages() {
  return (
    <Routes>
      <Route index element={<ZonesPage />} />
      <Route path=":zone" element={<ZoneOfAddress />} />
      <Route path="*" element={<PageNotFound level={2} />} />
    </Routes>
  )
}
