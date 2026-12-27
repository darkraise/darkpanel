import type { ComponentProps } from "react"
import { DropdownMenuItem, DropdownMenuSeparator } from "darkraise-ui/components/dropdown-menu"

// DeleteItem is the last item of a row menu, the one that takes something away: it stands
// apart from the others and in the destructive colour.
export function DeleteItem(props: ComponentProps<typeof DropdownMenuItem>) {
  return (
    <>
      <DropdownMenuSeparator />
      <DropdownMenuItem className="text-destructive-text focus:text-destructive-text" {...props} />
    </>
  )
}
