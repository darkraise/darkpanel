import { lazy, Suspense } from "react"
import { Route, Routes } from "react-router"
import { PageNotFound } from "@/components/page-not-found"
import { Loading } from "@/components/section"
import { usePageTitle } from "@/lib/page-title"
import { AccountPanel } from "./account-panel"
import { ConnectorsPage } from "./connectors-page"
import { CloudflareHead } from "./head"
import { HostnamesPage } from "./hostnames-page"
import { TunnelsPage } from "./tunnels-page"

const DnsPages = lazy(() => import("./dns/dns-pages"))

// The targets are absolute: inside the splat route a relative link resolves against the open page.
const LINKS = [
  { to: "/cloudflare", label: "Account", end: true },
  { to: "/cloudflare/tunnels", label: "Tunnels" },
  { to: "/cloudflare/connectors", label: "Connectors" },
  { to: "/cloudflare/hostnames", label: "Hostnames" },
  { to: "/cloudflare/dns", label: "DNS" },
]

export default function CloudflareGlobal() {
  usePageTitle("Cloudflare")
  return (
    <div className="flex flex-col gap-6">
      <CloudflareHead links={LINKS} />
      <Routes>
        <Route index element={<AccountPanel />} />
        <Route path="tunnels" element={<TunnelsPage />} />
        <Route path="connectors" element={<ConnectorsPage />} />
        <Route path="hostnames" element={<HostnamesPage />} />
        <Route
          path="dns/*"
          element={
            <Suspense fallback={<Loading label="Loading DNS" />}>
              <DnsPages />
            </Suspense>
          }
        />
        <Route path="*" element={<PageNotFound level={2} />} />
      </Routes>
    </div>
  )
}
