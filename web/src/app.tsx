import { lazy, Suspense } from "react"
import { Route, Routes } from "react-router"
import { Spinner } from "darkraise-ui/components/spinner"
import { PageNotFound } from "@/components/page-not-found"
import { StepUpScope } from "@/components/step-up-dialog"
import { globalPages, moduleRegistry } from "@/modules/registry"
import type { GlobalPage } from "@/modules/types"
import { AlertsPage } from "@/pages/alerts"
import { EnrollPage } from "@/pages/enroll"
import { GroupsPage } from "@/pages/groups"
import { HostPage } from "@/pages/host"
import { HostsPage } from "@/pages/hosts"
import { LoginPage } from "@/pages/login"
import { RolloutsPage } from "@/pages/rollouts"
import { TailnetDevicesPage } from "@/pages/tailnet-devices"
import { TokensPage } from "@/pages/tokens"
import { UsersPage } from "@/pages/users"
import { RequireAdmin, RequireSession, SessionProvider } from "@/session/session"
import { Shell } from "@/shell"

const MonitorsRoutes = lazy(() => import("@/modules/monitors/routes"))

// The M10, M11 and M12 state boards are a development tool: in a production build the
// condition is false, so the route and its chunk are left out.
const M10Boards = import.meta.env.DEV ? lazy(() => import("@/boards/m10-boards").then((m) => ({ default: m.M10Boards }))) : null
const M11Boards = import.meta.env.DEV ? lazy(() => import("@/boards/m11-boards").then((m) => ({ default: m.M11Boards }))) : null
const M12Boards = import.meta.env.DEV ? lazy(() => import("@/boards/m12-boards").then((m) => ({ default: m.M12Boards }))) : null
const TailnetDevicesBoards = import.meta.env.DEV
  ? lazy(() => import("@/boards/tailnet-devices-boards").then((m) => ({ default: m.TailnetDevicesBoards })))
  : null
const BaselineBoards = import.meta.env.DEV ? lazy(() => import("@/boards/baseline-boards").then((m) => ({ default: m.BaselineBoards }))) : null
const RegistryBoards = import.meta.env.DEV ? lazy(() => import("@/boards/registry-boards").then((m) => ({ default: m.RegistryBoards }))) : null
const M14DnsBoards = import.meta.env.DEV ? lazy(() => import("@/boards/m14-dns-boards").then((m) => ({ default: m.M14DnsBoards }))) : null
const M14DockerBoards = import.meta.env.DEV ? lazy(() => import("@/boards/m14-docker-nftables-boards").then((m) => ({ default: m.M14DockerBoards }))) : null

const SECURITY: GlobalPage = { path: "security", label: "Security", routes: lazy(() => import("@/pages/security").then((m) => ({ default: m.SecurityPage }))) }

const AUDIT: GlobalPage = { path: "audit", label: "Audit log", routes: lazy(() => import("@/pages/audit").then((m) => ({ default: m.AuditPage }))) }
const CHANGE: GlobalPage = { path: "changes/:changeId", label: "the change", routes: lazy(() => import("@/pages/change").then((m) => ({ default: m.ChangePage }))) }

// The settings that an admin seldom opens load when they are opened, as the start of the
// page has a size limit (web/bundle_size_test.go).
const SELDOM_SETTINGS: GlobalPage[] = [
  { path: "settings/sign-in", label: "Sign-in", routes: lazy(() => import("@/pages/sign-in-settings").then((m) => ({ default: m.SignInSettingsPage }))) },
  { path: "settings/notifications", label: "Notifications", routes: lazy(() => import("@/pages/notifications").then((m) => ({ default: m.NotificationsPage }))) },
  { path: "settings/backup-destinations", label: "Backup destinations", routes: lazy(() => import("@/pages/backup-destinations").then((m) => ({ default: m.BackupDestinationsPage }))) },
]

function GlobalPageView({ page }: { page: GlobalPage }) {
  const PageRoutes = page.routes
  return (
    <Suspense fallback={<Spinner aria-label={`Loading ${page.label}`} />}>
      <PageRoutes />
    </Suspense>
  )
}

// The routes of spec section 17. Every route but /login, /enroll and the
// development boards sits behind the session guard, the modules' global pages included;
// the admin settings and the Network pages also sit behind the admin guard.
export function App() {
  return (
    <SessionProvider>
      <StepUpScope />
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="/enroll" element={<EnrollPage />} />
        {M10Boards && import.meta.env.DEV && (
          <Route
            path="/__boards/m10"
            element={
              <Suspense fallback={<Spinner aria-label="Loading boards" />}>
                <M10Boards />
              </Suspense>
            }
          />
        )}
        {M11Boards && import.meta.env.DEV && (
          <Route
            path="/__boards/m11"
            element={
              <Suspense fallback={<Spinner aria-label="Loading boards" />}>
                <M11Boards />
              </Suspense>
            }
          />
        )}
        {M12Boards && import.meta.env.DEV && (
          <Route
            path="/__boards/m12"
            element={
              <Suspense fallback={<Spinner aria-label="Loading boards" />}>
                <M12Boards />
              </Suspense>
            }
          />
        )}
        {TailnetDevicesBoards && import.meta.env.DEV && (
          <Route
            path="/__boards/tailnet-devices"
            element={
              <Suspense fallback={<Spinner aria-label="Loading boards" />}>
                <TailnetDevicesBoards />
              </Suspense>
            }
          />
        )}
        {BaselineBoards && import.meta.env.DEV && (
          <Route
            path="/__boards/baseline"
            element={
              <Suspense fallback={<Spinner aria-label="Loading boards" />}>
                <BaselineBoards />
              </Suspense>
            }
          />
        )}
        {RegistryBoards && import.meta.env.DEV && (
          <Route
            path="/__boards/registry"
            element={
              <Suspense fallback={<Spinner aria-label="Loading boards" />}>
                <RegistryBoards />
              </Suspense>
            }
          />
        )}
        {M14DnsBoards && import.meta.env.DEV && (
          <Route
            path="/__boards/m14-dns"
            element={
              <Suspense fallback={<Spinner aria-label="Loading boards" />}>
                <M14DnsBoards />
              </Suspense>
            }
          />
        )}
        {M14DockerBoards && import.meta.env.DEV && (
          <Route
            path="/__boards/m14-docker"
            element={
              <Suspense fallback={<Spinner aria-label="Loading boards" />}>
                <M14DockerBoards />
              </Suspense>
            }
          />
        )}
        <Route
          element={
            <RequireSession>
              <Shell />
            </RequireSession>
          }
        >
          <Route index element={<HostsPage />} />
          <Route path="hosts/:hostId" element={<HostPage />} />
          <Route path="hosts/:hostId/:moduleId/*" element={<HostPage />} />
          <Route path="alerts" element={<AlertsPage />} />
          <Route
            path="monitors/*"
            element={
              <Suspense fallback={<Spinner aria-label="Loading Monitors" />}>
                <MonitorsRoutes />
              </Suspense>
            }
          />
          <Route path={SECURITY.path} element={<GlobalPageView page={SECURITY} />} />
          <Route path={AUDIT.path} element={<GlobalPageView page={AUDIT} />} />
          <Route path="rollouts" element={<RolloutsPage />} />
          <Route path={CHANGE.path} element={<GlobalPageView page={CHANGE} />} />
          <Route path="settings/tokens" element={<TokensPage />} />
          <Route path="settings/devices" element={<TailnetDevicesPage />} />
          <Route path="settings/users" element={<RequireAdmin><UsersPage /></RequireAdmin>} />
          <Route path="settings/groups" element={<RequireAdmin><GroupsPage /></RequireAdmin>} />
          {SELDOM_SETTINGS.map((page) => (
            <Route key={page.path} path={page.path} element={<RequireAdmin><GlobalPageView page={page} /></RequireAdmin>} />
          ))}
          {globalPages(moduleRegistry).map((page) => (
            <Route key={page.path} path={`${page.path}/*`} element={<RequireAdmin><GlobalPageView page={page} /></RequireAdmin>} />
          ))}
          <Route path="*" element={<PageNotFound />} />
        </Route>
      </Routes>
    </SessionProvider>
  )
}
