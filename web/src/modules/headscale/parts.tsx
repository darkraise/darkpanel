import { useId, useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { ExternalLink, MoreHorizontal } from "lucide-react"
import { Link } from "react-router"
import { Alert, AlertDescription, type AlertVariant } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { effectsQueryKey, listEffects } from "@/api/client"
import { LeavingButton } from "@/components/busy-button"
import { DeleteItem } from "@/components/delete-item"
import { ReviewDialog } from "@/components/review-dialog"
import { ReadState, ShowMore } from "@/components/section"
import type { Status } from "@/components/visual/status"
import { useMenuDialogFocus } from "@/lib/return-focus"
import type { Reviews } from "@/lib/reviews"
import type { Read } from "@/lib/use-failure"
import { asSentences, when, type ServerReview } from "./headscale"
import type { Offer, Seen, Trouble } from "./states"

// News reads out what became of the lines since the last reading, in one message.
export function News({ lines }: { lines: string[] }) {
  const [last, setLast] = useState({ lines, news: "" })
  if (lines.join("\n") !== last.lines.join("\n")) setLast({ lines, news: lines.filter((l) => !last.lines.includes(l)).join(". ") })
  return (
    <p role="status" className="sr-only">
      {last.news}
    </p>
  )
}

// AsOf says how old what a page shows is.
export function AsOf({ at }: { at: string }) {
  return <p className="text-sm text-muted-foreground">{`As of ${when(at)}`}</p>
}

// OfServer is what each list of a server is given.
export interface OfServer {
  server: Seen
  // Whether the server can be read and changed now. While it cannot, the last facts stay.
  live: boolean
}

interface ListRead extends Read {
  data: unknown
  dataUpdatedAt: number
}

// ListState stands above a list of a server: how its read stands, or of when the list is
// while the server cannot be read.
export function ListState({ what, read, live, truncated = false }: { what: string; read: ListRead; live: boolean; truncated?: boolean }) {
  return (
    <>
      {live ? <ReadState what={what} read={read} /> : read.data !== undefined && <AsOf at={new Date(read.dataUpdatedAt).toISOString()} />}
      {truncated && <p className="text-sm text-muted-foreground">Only the first 1,000 are shown.</p>}
    </>
  )
}

export const AT_ONCE = 100

// More is the foot of a list that shows AT_ONCE of its rows first.
export function More({ limit, of, thing, onMore }: { limit: number; of: number; thing: string; onMore: () => void }) {
  return of <= AT_ONCE ? null : <ShowMore shown={Math.min(limit, of)} of={of} thing={thing} more={of > limit} onMore={onMore} />
}

// Warning is what to know before a change, a sentence in each line.
export function Warning({ lines, label }: { lines: string[]; label?: string }) {
  return (
    <Alert variant="warning" role="note" aria-label={label}>
      <AlertDescription>
        <ul className="flex flex-col gap-1">
          {lines.map((line) => (
            <li key={line} className="wrap-anywhere">
              {line}
            </li>
          ))}
        </ul>
      </AlertDescription>
    </Alert>
  )
}

// NewTab leads out of a form that keeps what was typed.
export function NewTab({ to, children }: { to: string; children: string }) {
  return (
    <Link to={to} target="_blank" className="inline-flex max-w-full items-center gap-1 self-start text-sm underline underline-offset-4">
      <span className="min-w-0 wrap-anywhere">{children}</span> <span className="sr-only">in a new tab</span>
      <ExternalLink aria-hidden className="size-3.5 shrink-0" />
    </Link>
  )
}

export type MenuEntry = [label: string, open: () => void]

export interface DialogMenuProps {
  of: string
  disabled: boolean
  // Each opens a dialog.
  items: MenuEntry[]
  // The one that takes the thing away.
  last?: MenuEntry
}

export function DialogMenu({ of, disabled, items, last }: DialogMenuProps) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus((open: () => void) => open())
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" disabled={disabled} aria-label={`Actions for ${of}`}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        {items.map(([label, open]) => (
          <DropdownMenuItem key={label} onSelect={() => pick(open)}>
            {label}
          </DropdownMenuItem>
        ))}
        {last !== undefined && <DeleteItem onSelect={() => pick(last[1])}>{last[0]}</DeleteItem>}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

const VARIANT: Record<Status, AlertVariant> = { error: "destructive", warn: "warning", info: "info", ok: "default", off: "default" }

export type Opened = Extract<Offer, { open: unknown }>["open"]

export interface TroublesProps {
  troubles: Trouble[]
  checking: boolean
  // What is being got ready to open.
  opening?: Opened
  onReview: (review: ServerReview) => void
  onOpen: (what: Opened) => void
  onCheck: () => void
}

function OfferButton({ offer, opening, onReview, onOpen }: { offer: Offer } & Pick<TroublesProps, "opening" | "onReview" | "onOpen">) {
  const why = useId()
  if ("to" in offer) {
    return (
      <Button asChild size="sm" variant="outline">
        <Link to={offer.to}>{offer.label}</Link>
      </Button>
    )
  }
  const { label, reason } = offer
  return (
    <>
      <LeavingButton
        size="sm"
        variant="outline"
        busy={"open" in offer && opening === offer.open}
        disabled={reason !== undefined}
        aria-describedby={reason === undefined ? undefined : why}
        onClick={() => ("open" in offer ? onOpen(offer.open) : onReview(offer.review))}
      >
        {label}
      </LeavingButton>
      {reason !== undefined && (
        <span id={why} className="self-center text-xs wrap-anywhere">
          {reason}
        </span>
      )}
    </>
  )
}

// Troubles says what is wrong with a server, each with what can be done about it. One check
// looks at all of the server, so only the first trouble that it may settle offers it.
export function Troubles({ troubles, checking, opening, onReview, onOpen, onCheck }: TroublesProps) {
  const first = troubles.find((t) => t.check)?.id
  return troubles.map(({ id, status, lines, said = "", steps = [], offers = [] }) => (
    <Alert key={id} variant={VARIANT[status]} role="note">
      <AlertDescription className="flex flex-col items-start gap-2">
        <p className="wrap-anywhere">{lines.join(" ")}</p>
        {said !== "" && <p className="text-xs wrap-anywhere">{said}</p>}
        {steps.length > 0 && (
          <ol className="list-decimal ps-5">
            {steps.map((s) => (
              <li key={s} className="wrap-anywhere">
                {s}
              </li>
            ))}
          </ol>
        )}
        {(offers.length > 0 || id === first) && (
          <div className="flex flex-wrap gap-2">
            {offers.map((offer) => (
              <OfferButton key={offer.label} offer={offer} opening={opening} onReview={onReview} onOpen={onOpen} />
            ))}
            {id === first && (
              <LeavingButton size="sm" variant="outline" busy={checking} onClick={onCheck}>
                {checking ? "Checking" : "Check now"}
              </LeavingButton>
            )}
          </div>
        )}
      </AlertDescription>
    </Alert>
  ))
}

// Left says what a change left that a host ended as failed: nothing, or perhaps what it was to
// do, which only its effects tell.
function Left({ changeId, unchanged, doubtful }: { changeId: string; unchanged: string; doubtful?: string }) {
  const effects = useQuery({ queryKey: effectsQueryKey(changeId), queryFn: () => listEffects(changeId), retry: false })
  if (effects.isPending) return null
  return <p>{effects.data?.every((e) => e.state === "skipped" || e.state === "undone") ? unchanged : doubtful}</p>
}

// The ends of a change that failed without anything left to repair. A composite whose earlier
// steps were taken back is reverted.
const OVER = ["failed", "reverted", "interrupted"]

// ReviewServer shows the change of a server that a page reviews. A failed step's words stand
// there as sentences, and below them what the change left when nothing of it stands.
export function ReviewServer({ reviews }: { reviews: Reviews<ServerReview> }) {
  const { hostId, agent = false, unchanged, doubtful } = reviews.review ?? {}
  return (
    <ReviewDialog
      reviews={reviews}
      hostId={agent ? hostId : undefined}
      refusal={({ message, changeId, state = "" }) =>
        unchanged !== undefined &&
        changeId !== undefined &&
        OVER.includes(state) && (
          <Alert variant="destructive" role="alert">
            <AlertDescription className="flex flex-col gap-1 wrap-anywhere">
              <p>{asSentences(message)}</p>
              {agent ? <Left changeId={changeId} unchanged={unchanged} doubtful={doubtful} /> : <p>{unchanged}</p>}
            </AlertDescription>
          </Alert>
        )
      }
    />
  )
}
