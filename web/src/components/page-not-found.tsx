import type { ReactNode } from "react"
import { Link } from "react-router"
import { FileQuestionMark, type LucideIcon } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { usePageTitle } from "@/lib/page-title"

export interface PageNotFoundProps {
  icon?: LucideIcon
  title?: string
  description?: ReactNode
  // Where its one button leads.
  to?: string
  label?: string
  // 2 where the page has an h1 above it.
  level?: 1 | 2
}

// PageNotFound stands in place of a page, a host or a change that is not there. The kit's
// EmptyState, whose markup it repeats, titles itself with an h3, which would skip a level.
export function PageNotFound({
  icon: Icon = FileQuestionMark,
  title = "Page not found",
  description = "Nothing lives at this address.",
  to = "/",
  label = "Go to Hosts",
  level = 1,
}: PageNotFoundProps) {
  usePageTitle(title)
  const Heading = level === 1 ? "h1" : "h2"
  return (
    <div className="dr-empty-state">
      <div className="dr-empty-state-icon">
        <Icon aria-hidden />
      </div>
      <Heading className="dr-empty-state-title">{title}</Heading>
      <p className="dr-empty-state-description wrap-anywhere">{description}</p>
      <div className="dr-empty-state-action">
        <Button asChild>
          <Link to={to}>{label}</Link>
        </Button>
      </div>
    </div>
  )
}
