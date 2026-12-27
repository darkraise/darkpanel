import { useEffect, useState, type ReactNode } from "react"
import { useLocation } from "react-router"
import { Menu, PanelLeft, PanelLeftClose, Search } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { Sheet, SheetContent, SheetHeader, SheetTitle, SheetTrigger } from "darkraise-ui/components/sheet"
import { TooltipProvider } from "darkraise-ui/components/tooltip"
import { UiLabelsProvider, useUiLabels } from "darkraise-ui/labels"
import { BrandLogo, SidebarNav, SidebarProvider, SkipLink, UserMenu, useRouteFocus, useShellStyle, type NavGroup } from "darkraise-ui/layout"
import { ThemeSwitcher } from "darkraise-ui/theme"
import { SearchDialog, type Place } from "./search-dialog"

const SHORTCUT = /Mac|iPhone|iPad|iPod/.test(navigator.userAgent) ? "⌘K" : "Ctrl K"
const LABELS = { userMenu: { profile: "Password and code", logout: "Sign out" } }

export interface FrameProps {
  nav: NavGroup[]
  // What stands below the navigation, in the sidebar and in the drawer.
  footer: ReactNode
  // Where the search leads.
  places: Place[]
  user?: { name: string; email: string }
  onProfile: () => void
  onLogout: () => void
  children: ReactNode
}

function Drawer({ nav, footer }: Pick<FrameProps, "nav" | "footer">) {
  const { pathname } = useLocation()
  // The page that the drawer was opened over: any other one closes it.
  const [over, setOver] = useState<string | null>(null)
  return (
    <Sheet open={over === pathname} onOpenChange={(open) => setOver(open ? pathname : null)}>
      <SheetTrigger asChild>
        <Button variant="ghost" size="icon" className="dr-mobile-drawer-trigger">
          <Menu aria-hidden className="size-[var(--icon-size-lg)]" />
          <span className="sr-only">Open menu</span>
        </Button>
      </SheetTrigger>
      <SheetContent
        side="start"
        className="dr-mobile-drawer-content"
        onClick={(e) => {
          // The link of the page that is open already changes no path.
          if (e.target instanceof Element && e.target.closest("a") !== null) setOver(null)
        }}
      >
        <SheetHeader>
          <SheetTitle>Navigation</SheetTitle>
        </SheetHeader>
        <SidebarProvider collapsed={false}>
          <div className="dr-mobile-drawer-body">
            <SidebarNav nav={nav} />
          </div>
          <div className="dr-mobile-drawer-section" data-position="footer">
            {footer}
          </div>
        </SidebarProvider>
      </SheetContent>
    </Sheet>
  )
}

// Frame is the kit's SidebarLayout put together from its parts, with the same classes: that
// one keeps its drawer open over the page just chosen, has no search on a phone, and its
// search knows no more of a page than its label.
export function Frame({ nav, footer, places, user, onProfile, onLogout, children }: FrameProps) {
  useRouteFocus()
  const shellStyle = useShellStyle()
  const labels = useUiLabels().layout
  const [collapsed, setCollapsed] = useState(false)
  const [searching, setSearching] = useState(false)

  useEffect(() => {
    function onKeyDown(e: KeyboardEvent) {
      if (e.key.toLowerCase() !== "k" || !(e.metaKey || e.ctrlKey)) return
      e.preventDefault()
      setSearching((open) => !open)
    }
    window.addEventListener("keydown", onKeyDown)
    return () => window.removeEventListener("keydown", onKeyDown)
  }, [])

  const Toggle = collapsed ? PanelLeft : PanelLeftClose
  const toggle = (
    <Button
      variant="ghost"
      size="icon"
      className="dr-sidebar-nav-item dr-sidebar-layout-toggle"
      aria-label={collapsed ? labels.expandSidebar : labels.collapseSidebar}
      onClick={() => setCollapsed(!collapsed)}
    >
      <Toggle aria-hidden className="dr-icon-inline size-[var(--icon-size)]" />
    </Button>
  )
  const named = labels.searchWithShortcut(SHORTCUT)

  return (
    <TooltipProvider>
      <SidebarProvider collapsed={collapsed}>
        <div className="dr-shell dr-sidebar-layout" data-structure="sidebar" data-shell-style={shellStyle}>
          <SkipLink>{labels.skipToContent}</SkipLink>
          <aside aria-label="Primary" aria-expanded={!collapsed} data-region="nav" className="dr-sidebar-layout-aside theme-transition" data-collapsed={collapsed || undefined}>
            <div data-seam className="dr-sidebar-layout-aside-header">
              {collapsed ? (
                <div className="dr-sidebar-layout-brand-slot">
                  <BrandLogo collapsed />
                  {toggle}
                </div>
              ) : (
                <>
                  <BrandLogo collapsed={false} />
                  {toggle}
                </>
              )}
            </div>
            <div className="dr-sidebar-layout-search">
              <Button
                variant="outline"
                size={collapsed ? "icon" : undefined}
                className="dr-search-command-trigger"
                data-collapsed={collapsed || undefined}
                aria-label={collapsed ? named : undefined}
                title={collapsed ? named : undefined}
                onClick={() => setSearching(true)}
              >
                <Search aria-hidden className="size-[var(--icon-size)]" />
                {!collapsed && (
                  <>
                    <span>{labels.search}</span>
                    <kbd className="dr-search-command-shortcut">{SHORTCUT}</kbd>
                  </>
                )}
              </Button>
            </div>
            <div className="dr-sidebar-layout-nav-scroll">
              <SidebarNav nav={nav} />
            </div>
            <div data-seam className="dr-sidebar-layout-aside-section" data-position="footer">
              {footer}
            </div>
          </aside>
          <header data-region="bar" className="dr-layout-header theme-transition">
            <Drawer nav={nav} footer={footer} />
            <div className="dr-layout-header-end">
              <Button variant="ghost" size="icon" className="md:hidden" aria-label="Search" onClick={() => setSearching(true)}>
                <Search aria-hidden className="size-[var(--icon-size)]" />
              </Button>
              <ThemeSwitcher />
              <UiLabelsProvider value={LABELS}>
                <UserMenu user={user} onProfile={onProfile} onLogout={onLogout} />
              </UiLabelsProvider>
            </div>
          </header>
          <main id="main-content" tabIndex={-1} data-region="content" className="dr-sidebar-layout-content" data-content>
            {children}
          </main>
        </div>
        <SearchDialog open={searching} onOpenChange={setSearching} places={places} />
      </SidebarProvider>
    </TooltipProvider>
  )
}
