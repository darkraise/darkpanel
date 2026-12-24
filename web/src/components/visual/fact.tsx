import { Link } from "react-router"
import { Badge } from "darkraise-ui/components/badge"
import { cn } from "darkraise-ui/lib"

// A secret value is read from its text alone: an aria-label would copy it
// into an attribute that accessibility snapshots and traces record. With to the
// value is a link to that page, which has a name of its own. The title is what a
// name stands for, such as an id.
export function Fact({ label, value, mono, secret, to, title }: { label: string; value: string; mono?: boolean; secret?: boolean; to?: string; title?: string }) {
  return (
    <Badge variant="outline" title={title} aria-label={secret || to !== undefined ? undefined : `${label}: ${value}`} className="max-w-full gap-1.5 whitespace-normal">
      <span className="text-muted-foreground shrink-0">{label}</span>
      <span className={cn("min-w-0 wrap-anywhere", mono && "font-mono")}>
        {to === undefined ? (
          value
        ) : (
          <Link to={to} className="underline underline-offset-4">
            {value}
          </Link>
        )}
      </span>
    </Badge>
  )
}
