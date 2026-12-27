import type { ReactNode } from "react"
import { Link } from "react-router"
import { ChevronRight, type LucideIcon } from "lucide-react"
import { StatusPill } from "./status-pill"
import type { Status } from "./status"

export interface SectionHeaderProps {
  icon?: LucideIcon
  title: string
  status?: { status: Status; label: string; icon?: LucideIcon; live?: boolean }
  // One line on what the page is for, at most 90 characters.
  description?: ReactNode
  // The way back, first to last; the page itself is the title and is left out.
  breadcrumbs?: { label: string; to: string }[]
  actions?: ReactNode
  // 1 for the title of a page, 2 for that of a section or of a page of a host.
  level?: 1 | 2
}

export function SectionHeader({ icon: Icon, title, status, description, breadcrumbs = [], actions, level = 2 }: SectionHeaderProps) {
  const Heading = level === 1 ? "h1" : "h2"
  const size = level === 1 ? "text-2xl" : "text-lg"
  return (
    <div className="flex min-w-0 flex-col gap-1">
      {breadcrumbs.length > 0 && (
        <nav aria-label="Breadcrumb">
          <ol className="flex flex-wrap items-center gap-1 text-sm text-muted-foreground">
            {breadcrumbs.map(({ label, to }) => (
              <li key={to} className="flex min-w-0 items-center gap-1">
                <Link to={to} className="py-0.5 wrap-anywhere underline-offset-4 hover:text-foreground hover:underline">
                  {label}
                </Link>
                <ChevronRight aria-hidden className="size-4 shrink-0" />
              </li>
            ))}
          </ol>
        </nav>
      )}
      <div className="flex flex-wrap items-center gap-2">
        {Icon && <Icon aria-hidden className={`shrink-0 text-muted-foreground ${level === 1 ? "size-6" : "size-5"}`} />}
        <Heading className={`min-w-0 font-semibold wrap-anywhere ${size}`}>{title}</Heading>
        {status && <StatusPill {...status} />}
        {actions && <div className="ms-auto flex flex-wrap items-center gap-2">{actions}</div>}
      </div>
      {description !== undefined && <p className="text-sm text-muted-foreground">{description}</p>}
    </div>
  )
}
