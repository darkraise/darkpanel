import { Server } from "lucide-react"
import { EmptyState } from "darkraise-ui/components/empty-state"

// NoHosts is what a member who sees no host reads in place of a page's lists.
export function NoHosts() {
  // darkraise-ui's EmptyState title is an h3, so a hidden h2 keeps the
  // heading levels under the page's h1 from skipping one.
  return (
    <>
      <h2 className="sr-only">Host list</h2>
      <EmptyState icon={<Server aria-hidden />} title="No hosts yet" description="An admin can give you access to hosts." />
    </>
  )
}
