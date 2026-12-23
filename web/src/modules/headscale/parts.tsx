import { useState } from "react"
import { MoreHorizontal } from "lucide-react"
import { Link } from "react-router"
import { Alert, AlertDescription, type AlertVariant } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { LeavingButton } from "@/components/busy-button"
import { ReviewDialog } from "@/components/review-dialog"
import type { Status } from "@/components/visual/status"
import { useMenuDialogFocus } from "@/lib/return-focus"
import type { Reviews } from "@/lib/reviews"
import { asSentences, type ServerReview } from "./headscale"
import type { Offer, Trouble } from "./states"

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

export interface ServerMenuProps {
  of: string
  disabled: boolean
  // Each opens a dialog.
  items: [label: string, open: () => void][]
}

export function ServerMenu({ of, disabled, items }: ServerMenuProps) {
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
  if ("to" in offer) {
    return (
      <Button asChild size="sm" variant="outline">
        <Link to={offer.to}>{offer.label}</Link>
      </Button>
    )
  }
  return (
    <LeavingButton size="sm" variant="outline" busy={"open" in offer && opening === offer.open} onClick={() => ("open" in offer ? onOpen(offer.open) : onReview(offer.review))}>
      {offer.label}
    </LeavingButton>
  )
}

// Troubles says what is wrong with a server, each with what can be done about it.
export function Troubles({ troubles, checking, opening, onReview, onOpen, onCheck }: TroublesProps) {
  return troubles.map(({ id, status, lines, said = "", steps = [], offers = [], check = false }) => (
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
        {(offers.length > 0 || check) && (
          <div className="flex flex-wrap gap-2">
            {offers.map((offer) => (
              <OfferButton key={offer.label} offer={offer} opening={opening} onReview={onReview} onOpen={onOpen} />
            ))}
            {check && (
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

// ReviewServer shows the change of a server that a page reviews. A failed step's words stand
// there as sentences, and below them what the change left when nothing of it stands.
export function ReviewServer({ reviews }: { reviews: Reviews<ServerReview> }) {
  const { hostId, agent, unchanged } = reviews.review ?? {}
  return (
    <ReviewDialog
      reviews={reviews}
      hostId={agent === true ? hostId : undefined}
      refusal={({ message, state }) =>
        unchanged !== undefined &&
        state === "failed" && (
          <Alert variant="destructive" role="alert">
            <AlertDescription className="flex flex-col gap-1 wrap-anywhere">
              <p>{asSentences(message)}</p>
              <p>{unchanged}</p>
            </AlertDescription>
          </Alert>
        )
      }
    />
  )
}
