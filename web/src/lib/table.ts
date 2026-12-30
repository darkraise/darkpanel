// darkraise-ui's Table scrolls inside its own wrapper, which takes no props. A
// table whose rows hold only text leaves nothing in that scroller for Tab to
// reach, so a keyboard user could not scroll it: this ref callback makes the
// wrapper a named, focusable region.
export function focusableScroller(label: string) {
  return (table: HTMLTableElement | null) => {
    const wrapper = table?.parentElement
    if (wrapper === null || wrapper === undefined) return
    wrapper.setAttribute("tabindex", "0")
    wrapper.setAttribute("role", "region")
    wrapper.setAttribute("aria-label", label)
  }
}

// When its frame is narrower than 48rem a table lays out as stacked cards:
// its header row is kept for screen readers only, each row is a bordered card,
// and each cell a line that shows its column's name from its data-label first.
// The frame, not the viewport, decides, because the sidebar takes a third of a
// 768 px screen. The kit gives every cell a fixed height and no wrapping,
// which a card's lines must undo.
export const STACKED_FRAME = "@container"
export const STACKED_TABLE = "@max-3xl:block"
export const STACKED_HEAD = "@max-3xl:sr-only"
export const STACKED_BODY = "@max-3xl:flex @max-3xl:flex-col @max-3xl:gap-3"
export const STACKED_ROW = "@max-3xl:flex @max-3xl:flex-col @max-3xl:gap-1 @max-3xl:rounded-lg @max-3xl:border @max-3xl:border-border @max-3xl:p-3"
export const STACKED_CELL =
  "@max-3xl:flex @max-3xl:max-w-none @max-3xl:items-center @max-3xl:whitespace-normal @max-3xl:text-right @max-3xl:wrap-anywhere @max-3xl:justify-between @max-3xl:gap-3 @max-3xl:h-auto @max-3xl:overflow-visible @max-3xl:p-0 @max-3xl:text-left @max-3xl:before:shrink-0 @max-3xl:before:text-xs @max-3xl:before:text-muted-foreground @max-3xl:before:content-[attr(data-label)]"
// A cell that needs the whole width of the card has its column's name above it.
export const STACKED_WIDE_CELL =
  "@max-3xl:flex @max-3xl:max-w-none @max-3xl:flex-col @max-3xl:items-start @max-3xl:gap-1 @max-3xl:whitespace-normal @max-3xl:wrap-anywhere @max-3xl:h-auto @max-3xl:overflow-visible @max-3xl:p-0 @max-3xl:before:text-xs @max-3xl:before:text-muted-foreground @max-3xl:before:content-[attr(data-label)]"

// WRAPPED is an element of a cell whose text wraps. It needs a share of the frame
// beside it as its greatest width, such as max-w-[20cqi], and then neither squeezes
// another column nor is squeezed.
export const WRAPPED = "w-max whitespace-normal wrap-anywhere @max-3xl:w-auto @max-3xl:max-w-none"

// The same for a table whose columns and buttons need some 950 px. A window of 1280 px
// leaves it 954 beside the side menu, so it stacks just below that.
export const WIDE_TABLE = "@max-[59.5rem]:block"
export const WIDE_HEAD = "@max-[59.5rem]:sr-only"
export const WIDE_BODY = "@max-[59.5rem]:flex @max-[59.5rem]:flex-col @max-[59.5rem]:gap-3"
export const WIDE_ROW = "@max-[59.5rem]:flex @max-[59.5rem]:flex-col @max-[59.5rem]:gap-1 @max-[59.5rem]:rounded-lg @max-[59.5rem]:border @max-[59.5rem]:border-border @max-[59.5rem]:p-3"
export const WIDE_CELL =
  "@max-[59.5rem]:flex @max-[59.5rem]:max-w-none @max-[59.5rem]:items-center @max-[59.5rem]:justify-between @max-[59.5rem]:gap-3 @max-[59.5rem]:h-auto @max-[59.5rem]:overflow-visible @max-[59.5rem]:whitespace-normal @max-[59.5rem]:wrap-anywhere @max-[59.5rem]:text-right @max-[59.5rem]:p-0 @max-[59.5rem]:before:shrink-0 @max-[59.5rem]:before:text-xs @max-[59.5rem]:before:text-muted-foreground @max-[59.5rem]:before:content-[attr(data-label)]"

// The same for a table in a sheet, which is never as wide as 48rem: it stacks
// below 28rem.
export const SHEET_TABLE = "@max-md:block"
export const SHEET_HEAD = "@max-md:sr-only"
export const SHEET_BODY = "@max-md:flex @max-md:flex-col @max-md:gap-2"
export const SHEET_ROW = "@max-md:flex @max-md:flex-col @max-md:gap-1 @max-md:rounded-lg @max-md:border @max-md:border-border @max-md:p-3"
export const SHEET_CELL =
  "@max-md:flex @max-md:max-w-none @max-md:items-center @max-md:whitespace-normal @max-md:wrap-anywhere @max-md:justify-between @max-md:gap-3 @max-md:h-auto @max-md:overflow-visible @max-md:p-0 @max-md:before:shrink-0 @max-md:before:text-xs @max-md:before:text-muted-foreground @max-md:before:content-[attr(data-label)]"
