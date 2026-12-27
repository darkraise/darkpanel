import { NavLink } from "react-router"
import { Cloud } from "lucide-react"
import { SectionHeader } from "@/components/visual/section-header"

export interface PageLink {
  to: string
  label: string
  // Whether only the address itself, and none below it, is this page.
  end?: boolean
}

// CloudflareHead is what stands above each of the Cloudflare pages.
export function CloudflareHead({ links }: { links: PageLink[] }) {
  return (
    <>
      <SectionHeader level={1} icon={Cloud} title="Cloudflare" description="The Cloudflare account, its tunnels and hostnames, and the DNS records of its domains." />
      <nav aria-label="Cloudflare pages" className="flex flex-wrap gap-x-4 gap-y-2">
        {links.map((l) => (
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
    </>
  )
}
