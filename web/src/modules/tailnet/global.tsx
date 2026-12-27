import { NavLink, Route, Routes } from "react-router"
import { Waypoints } from "lucide-react"
import { PageNotFound } from "@/components/page-not-found"
import { SectionHeader } from "@/components/visual/section-header"
import { usePageTitle } from "@/lib/page-title"
import { AccountPanel } from "./account-panel"
import { DevicesPage } from "./devices-page"
import { KeysPage } from "./keys-page"
import { PolicyPage } from "./policy-page"

const LINKS = [
  { to: "/tailnet", label: "Account", end: true },
  { to: "/tailnet/devices", label: "Devices", end: false },
  { to: "/tailnet/keys", label: "Auth keys", end: false },
  { to: "/tailnet/policy", label: "Policy", end: false },
]

export default function TailnetGlobal() {
  usePageTitle("Tailnet")
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader level={1} icon={Waypoints} title="Tailnet" description="The Tailscale account, its devices, auth keys and access policy." />
      <nav aria-label="Tailnet pages" className="flex gap-4">
        {LINKS.map((l) => (
          <NavLink
            key={l.to}
            to={l.to}
            end={l.end}
            className={({ isActive }) => (isActive ? "font-medium underline underline-offset-4" : "text-muted-foreground underline-offset-4 hover:underline")}
          >
            {l.label}
          </NavLink>
        ))}
      </nav>
      <Routes>
        <Route index element={<AccountPanel />} />
        <Route path="devices" element={<DevicesPage />} />
        <Route path="keys" element={<KeysPage />} />
        <Route path="policy" element={<PolicyPage />} />
        <Route path="*" element={<PageNotFound level={2} />} />
      </Routes>
    </div>
  )
}
