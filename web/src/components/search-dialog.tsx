import { Compass, type LucideIcon } from "lucide-react"
import { CommandDialog, CommandEmpty, CommandInput, CommandItem, CommandList } from "darkraise-ui/components/command"
import { useRouterAdapter } from "darkraise-ui/router"

export interface Place {
  label: string
  // What tells it from another of the same name: a host, or a group of the navigation.
  where?: string
  icon?: LucideIcon
  // Other words that find it.
  words?: string
  open: string | (() => void)
}

const textOf = ({ label, where = "", words = "" }: Place) => `${label} ${where} ${words}`.toLowerCase()

const holdsEach = (text: string, search: string) => (search.toLowerCase().split(/\s+/).every((word) => text.includes(word)) ? 1 : 0)

export function SearchDialog({ open, onOpenChange, places }: { open: boolean; onOpenChange: (open: boolean) => void; places: Place[] }) {
  // The adapter's way of leaving a page asks first where something would be lost.
  const navigate = useRouterAdapter().useNavigate()
  function go(to: Place["open"]) {
    onOpenChange(false)
    if (typeof to === "string") navigate(to)
    else to()
  }
  return (
    <CommandDialog open={open} onOpenChange={onOpenChange} title="Search" description="Find a page and go to it." filter={holdsEach}>
      <CommandInput placeholder="Go to a page" aria-label="Go to a page" />
      <CommandList aria-label="Pages">
        <CommandEmpty>No page found.</CommandEmpty>
        {places.map((place, i) => {
          const Icon = place.icon ?? Compass
          return (
            // Two places can share all their words, but each stands at its own index.
            <CommandItem key={i} value={textOf(place)} onSelect={() => go(place.open)}>
              <Icon aria-hidden className="me-2 size-[var(--icon-size)] shrink-0 text-muted-foreground" />
              <span className="min-w-0 truncate">{place.label}</span>
              {place.where !== undefined && <span className="ms-auto min-w-0 truncate ps-3 text-xs text-muted-foreground">{place.where}</span>}
            </CommandItem>
          )
        })}
      </CommandList>
    </CommandDialog>
  )
}
