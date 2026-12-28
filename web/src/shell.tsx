import { lazy, Suspense, useEffect, useState } from "react"
import { Outlet } from "react-router"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Activity, Archive, Bell, BellRing, Boxes, CircleHelp, ExternalLink, History, KeyRound, Laptop, LogIn, RefreshCw, Server, ShieldCheck, Users } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Toaster } from "darkraise-ui/components/sonner"
import { Tooltip, TooltipContent, TooltipTrigger } from "darkraise-ui/components/tooltip"
import { useSidebar, type NavGroup, type NavItem } from "darkraise-ui/layout"
import { HOSTS_QUERY_KEY, errorMessage, getListenerState, listHosts } from "@/api/client"
import { connectEvents, followChanges } from "@/api/events"
import type { Host } from "@/api/types"
import { Frame } from "@/components/frame"
import { LostConnection } from "@/components/lost-connection"
import { PageBoundary } from "@/components/page-boundary"
import type { Place } from "@/components/search-dialog"
import { InfoTip } from "@/components/visual/info-tip"
import { StatusPill } from "@/components/visual/status-pill"
import { statusIcon, type Status } from "@/components/visual/status"
import { AdminExposureBanner } from "@/modules/npm/banner"
import { PanelExposureBanner } from "@/modules/panel/banner"
import { hostTabs, moduleRegistry } from "@/modules/registry"
import { useSeenHosts } from "@/lib/seen-hosts"
import { USER_GUIDE } from "@/lib/user-guide"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"

// navigation lists each host with its module pages under Hosts, and the
// pages about all of them and those that belong to no host in groups of their own. Until the host list has
// loaded, Hosts has no children; a failed load is said in the footer. The
// Network pages and the admin settings are left out for anyone but an admin,
// and a module page out of the host's scope is left out of its host.
function navigation(hosts: Host[], admin: boolean): NavGroup[] {
  const hostItems: NavItem[] = hosts.map((host) => {
    const href = `/hosts/${encodeURIComponent(host.id)}`
    return {
      label: host.name,
      href,
      children: hostTabs(moduleRegistry, host).map((m) => ({ label: m.label, href: `${href}/${m.id}`, icon: m.icon })),
    }
  })
  const globals: NavItem[] = !admin
    ? []
    : moduleRegistry.flatMap((entry) =>
        entry.global === undefined ? [] : [{ label: entry.global.label, href: `/${entry.global.path}`, icon: entry.icon }],
      )
  const settings: NavItem[] = [
    ...(admin
      ? [
          { label: "Users", href: "/settings/users", icon: Users },
          { label: "Host groups", href: "/settings/groups", icon: Boxes },
          { label: "Sign-in", href: "/settings/sign-in", icon: LogIn },
          { label: "Notifications", href: "/settings/notifications", icon: Bell },
          { label: "Backup destinations", href: "/settings/backup-destinations", icon: Archive },
        ]
      : []),
    { label: "API tokens", href: "/settings/tokens", icon: KeyRound },
    { label: "Remembered devices", href: "/settings/devices", icon: Laptop },
  ]
  return [
    { items: [{ label: "Hosts", href: "/", icon: Server, children: hostItems }] },
    {
      label: "All hosts",
      items: [
        { label: "Alerts", href: "/alerts", icon: BellRing },
        { label: "Monitors", href: "/monitors", icon: Activity },
        { label: "Security", href: "/security", icon: ShieldCheck },
        { label: "Audit log", href: "/audit", icon: History },
        { label: "Rollouts", href: "/rollouts", icon: RefreshCw },
      ],
    },
    ...(globals.length === 0 ? [] : [{ label: "Network", items: globals }]),
    { label: "Settings", items: settings },
  ]
}

// What else finds a page: what people look for on it. By the address, or by the module of a
// page of a host.
const WORDS: Record<string, string> = {
  hostinfo: "cpu memory disk uptime metrics",
  system: "updates packages apt upgrade reboot",
  baseline: "checks hardening",
  firewall: "ufw ports rules",
  docker: "containers images volumes restart logs",
  databases: "postgresql mysql mariadb sql",
  stacks: "compose git deploy",
  tailscale: "vpn",
  wireguard: "vpn",
  npm: "npm proxy domains certificates https",
  services: "systemd logs journal restart",
  users: "accounts keys",
  fail2ban: "fail2ban bans",
  console: "terminal shell",
  jobs: "cron timer schedule",
  backups: "restore restic",
  tuning: "sysctl kernel",
  "/alerts": "rules",
  "/monitors": "uptime websites ping certificates tls",
  "/audit": "changes undo history logs",
  "/rollouts": "update darkpanel agents version",
  "/tailnet": "tailscale vpn",
  "/derp": "relay",
  "/headscale": "vpn tailscale",
  "/cloudflare": "tunnel dns domains",
  "/wireguard": "vpn",
  "/settings/users": "members roles invite",
  "/settings/sign-in": "oidc sso login",
  "/settings/notifications": "email ntfy telegram discord webhook",
  "/settings/backup-destinations": "s3 sftp restore",
  "/settings/tokens": "cli",
  "/settings/devices": "tailscale",
}

// placesOf lists the pages of the navigation for the search. Each page of a host names its
// host and each other one its group, so that two of the same name can be told apart.
function placesOf(nav: NavGroup[]): Place[] {
  return nav.flatMap(({ label: group, items }) =>
    items.flatMap((item) => [
      { label: item.label, where: group, icon: item.icon, words: WORDS[item.href], open: item.href },
      ...(item.children ?? []).flatMap((host) => [
        { label: host.label, where: "Host", icon: item.icon, words: "overview metrics charts load", open: host.href },
        ...(host.children ?? []).map((page) => ({
          label: page.label,
          where: host.label,
          icon: page.icon,
          words: WORDS[page.href.slice(host.href.length + 1)],
          open: page.href,
        })),
      ]),
    ]),
  )
}

const GUIDE = `${USER_GUIDE}/README.md`

function HelpLink() {
  const { collapsed } = useSidebar()
  const link = (
    <a href={GUIDE} target="_blank" rel="noopener" className="dr-sidebar-nav-item dr-sidebar-nav-link" data-collapsed={collapsed || undefined}>
      <span className="dr-sidebar-nav-icon">
        <CircleHelp aria-hidden className="dr-sidebar-nav-icon-svg" />
      </span>
      <span className={collapsed ? "sr-only" : "dr-sidebar-nav-label"}>
        Help<span className="sr-only">, the user guide in a new tab</span>
      </span>
      {!collapsed && <ExternalLink aria-hidden className="ms-auto size-3.5 shrink-0 text-muted-foreground" />}
    </a>
  )
  if (!collapsed) return link
  return (
    <Tooltip>
      <TooltipTrigger asChild>{link}</TooltipTrigger>
      <TooltipContent side="end">Help</TooltipContent>
    </Tooltip>
  )
}

// ListenerNotice says whether the controller is reached over Tailscale, and if not, whether
// only its own host can reach it (spec section 13). The controller's own message sits in the
// tip, and a collapsed sidebar has room for the tip alone.
function ListenerNotice() {
  const { collapsed } = useSidebar()
  const listeners = useQuery({ queryKey: ["listeners"], queryFn: getListenerState, refetchOnWindowFocus: true })
  if (listeners.isPending) return null
  let chip: { status: Status; label: string }
  let detail: string
  let advice = ""
  if (listeners.isError) {
    chip = { status: "error", label: "Listener state unavailable" }
    detail = errorMessage(listeners.error)
  } else {
    detail = listeners.data.message
    if (listeners.data.tailscaleBound) chip = { status: "ok", label: "Tailscale" }
    else if (detail.includes("loopback only")) {
      chip = { status: "warn", label: "Local access only" }
      advice = "Only the server itself can open Darkpanel. Connect it to Tailscale to open it from your other devices."
    } else chip = { status: "warn", label: "Not on Tailscale" }
  }
  return (
    <div className={collapsed ? "flex justify-center py-2" : "flex items-center gap-1 px-3 py-2"}>
      {!collapsed && <StatusPill live status={chip.status} label={chip.label} />}
      <InfoTip label={collapsed ? chip.label : "Listener details"} icon={collapsed ? statusIcon[chip.status] : undefined}>
        <span className="flex flex-col gap-1">
          {collapsed && <strong>{chip.label}</strong>}
          {advice !== "" && <span>{advice}</span>}
          <span>{detail}</span>
        </span>
      </InfoTip>
    </div>
  )
}

const AccountDialog = lazy(() => import("@/components/account-dialog"))

export function Shell() {
  const { session, logout } = useSession()
  const [logoutError, setLogoutError] = useState<string | null>(null)
  const client = useQueryClient()
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const { none } = useSeenHosts()
  const admin = isAdmin(session)
  const [account, setAccount] = useState(false)
  const [lostSince, setLostSince] = useState<string | null>(null)
  const [live, setLive] = useState(false)
  useEffect(
    () =>
      connectEvents(client, undefined, (open) => {
        setLive(open)
        setLostSince((since) => (open ? null : (since ?? new Date().toISOString())))
      }),
    [client],
  )
  useEffect(() => (live ? undefined : followChanges(client)), [live, client])

  async function logOut() {
    setLogoutError(null)
    try {
      await logout()
    } catch (err) {
      setLogoutError(`Signing out failed: ${errorMessage(err)}`)
    }
  }

  const nav = navigation(none ? [] : (hosts.data?.hosts ?? []), admin)
  const places: Place[] = [
    ...placesOf(nav),
    { label: "Password and code", where: "Your account", icon: KeyRound, words: "authenticator totp 2fa", open: () => setAccount(true) },
    { label: "Help", where: "User guide", icon: CircleHelp, words: "docs manual", open: () => void window.open(GUIDE, "_blank", "noopener") },
  ]
  return (
    <Frame
      nav={nav}
      places={places}
      user={session === null ? undefined : { name: session.user.username, email: `Role: ${session.user.role}` }}
      // The menu gives the focus back to its button after its exit, which would take it out
      // of a dialog that is open by then.
      onProfile={() => document.addEventListener("focusin", () => setAccount(true), { once: true })}
      onLogout={() => void logOut()}
      footer={
        <>
          {hosts.isError && !none && (
            <p role="status" className="px-3 py-2 text-xs text-destructive-text">
              {`Host list unavailable: ${errorMessage(hosts.error)}`}
            </p>
          )}
          <HelpLink />
          <ListenerNotice />
        </>
      }
    >
      {lostSince !== null && <LostConnection since={lostSince} />}
      {logoutError !== null && (
        <Alert variant="destructive" role="alert" className="mb-4">
          <AlertDescription>{logoutError}</AlertDescription>
        </Alert>
      )}
      {admin && (
        <>
          <AdminExposureBanner />
          <PanelExposureBanner />
        </>
      )}
      <PageBoundary>
        <Outlet />
      </PageBoundary>
      {account && (
        <Suspense>
          <AccountDialog onClose={() => setAccount(false)} />
        </Suspense>
      )}
      <Toaster />
    </Frame>
  )
}
