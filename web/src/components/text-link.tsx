import type { ComponentProps } from "react"
import { Button } from "darkraise-ui/components/button"

// TEXT_LINK is the look of a name that opens something.
export const TEXT_LINK = "underline underline-offset-4"

// OpenButton is such a name where it opens a sheet and not a page. A name that is cut
// would hide the line under it.
export function OpenButton({ className = "", ...props }: ComponentProps<typeof Button>) {
  return <Button variant="link" className={`h-auto justify-start p-0 text-start text-foreground [&_.truncate]:pb-1 ${TEXT_LINK} ${className}`} {...props} />
}
