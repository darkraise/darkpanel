import { useLayoutEffect, type ReactNode } from "react"
import { useSearchParams } from "react-router"
import { X } from "lucide-react"
import { DialogHeader } from "darkraise-ui/components/dialog"

// What the state boards of a feature are drawn with. A board is made of the parts that
// the pages are made of, and sheets, dialogs and menus stand open in place, as frames.

// The width that the sidebar and the frame of the page leave to a page.
export const PAGE = "flex w-[calc(100vw-66px)] max-w-[1126px] flex-col gap-6 max-md:mx-[33px] md:w-[calc(100vw-314px)]"

// A sheet or a dialog, without its width.
export const FRAME = "relative flex flex-col gap-4 overflow-hidden border-(--dialog-border) bg-(--dialog-fill) p-6 shadow-md"

export function Tag({ children }: { children: string }) {
  return <span className="font-mono text-xs text-muted-foreground max-md:mx-[33px]">{children}</span>
}

// Bubble draws an open info tip, or, with a title, a toast.
export function Bubble({ title, children }: { title?: string; children?: ReactNode }) {
  return (
    <div className="flex w-[309px] flex-col gap-1 rounded-md border border-border bg-popover px-4 py-3 text-sm shadow-md max-md:mx-[33px]">
      {title !== undefined && <span className="font-medium">{title}</span>}
      {children !== undefined && <span className={title === undefined ? undefined : "text-muted-foreground"}>{children}</span>}
    </div>
  )
}

// MenuFrame draws an open menu.
export function MenuFrame({ children }: { children: ReactNode }) {
  return <div className="dr-menu-content w-fit max-md:mx-[33px]">{children}</div>
}

export function MenuItemFrame({ disabled = false, children }: { disabled?: boolean; children: ReactNode }) {
  return (
    <div aria-disabled={disabled || undefined} data-disabled={disabled || undefined} className="dr-menu-item">
      {children}
    </div>
  )
}

export function Close() {
  return <X aria-hidden className="absolute end-5 top-5 size-4 text-muted-foreground" />
}

export function DialogFrame({ title, description, wide = false, children }: { title: string; description: string; wide?: boolean; children: ReactNode }) {
  return (
    <div role="group" aria-label={title} className={`${FRAME} ${wide ? "w-screen max-w-4xl md:w-[calc(100vw-98px)]" : "w-screen max-w-lg"} rounded-lg border`}>
      <DialogHeader>
        <h3 className="dr-dialog-title px-6 sm:ps-0">{title}</h3>
        <p className="dr-overlay-description">{description}</p>
      </DialogHeader>
      <Close />
      {children}
    </div>
  )
}

export type Views = Record<string, [heading: string, view: ReactNode]>

// Boards shows the states of the board that the address names, or of all.
export function Boards({ name, title, boards }: { name: string; title: string; boards: Record<string, Views> }) {
  const [params] = useSearchParams()
  const only = params.get("board") ?? ""
  // The kit pins html and body to the viewport for its app shell; a board
  // taller than the viewport would be screenshotted blank below the fold.
  useLayoutEffect(() => {
    const els = [document.documentElement, document.body]
    const saved = els.map((el) => [el.style.height, el.style.overflow] as const)
    for (const el of els) {
      el.style.height = "auto"
      el.style.overflow = "visible"
    }
    return () =>
      els.forEach((el, i) => {
        el.style.height = saved[i]![0]
        el.style.overflow = saved[i]![1]
      })
  }, [])
  return (
    <main className="min-h-screen bg-background text-foreground md:p-6">
      <h1 className="sr-only">{title}</h1>
      {(only in boards ? [only] : Object.keys(boards)).map((board) => (
        <div key={board} data-testid={`${name}-board-${board}`} className="mx-auto mb-6 flex max-w-[1176px] flex-col items-start gap-6">
          {Object.entries(boards[board]!).map(([state, [heading, view]]) => (
            <section key={state} id={`${board}-${state}`} aria-labelledby={`${board}-${state}-title`} className="flex w-full max-w-full flex-col gap-4 border-border bg-primary/8 py-6 max-md:border-y md:w-fit md:rounded-lg md:border md:px-6">
              <h2 id={`${board}-${state}-title`} className="text-sm font-semibold tracking-wide text-muted-foreground uppercase max-md:mx-[33px]">
                {heading}
              </h2>
              {view}
            </section>
          ))}
        </div>
      ))}
    </main>
  )
}
