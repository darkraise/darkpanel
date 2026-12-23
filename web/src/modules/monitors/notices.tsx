import type { ReactNode } from "react"
import { Link } from "react-router"
import { TriangleAlert } from "lucide-react"
import { LeavingButton } from "@/components/busy-button"
import type { Ask } from "./ask"
import { placePath } from "./links"
import { momentText, sentence } from "./monitors"
import type { MonitorList, Place } from "./types"

// How many places are named; the others are only counted.
const NAMED = 3
const LINK = "underline underline-offset-4"

const monitors = (n: number) => `${n} ${n === 1 ? "monitor" : "monitors"}`

function Notice({ action, children }: { action?: ReactNode; children: ReactNode }) {
  return (
    <li className="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-md border border-border p-3 text-sm">
      <span className="flex min-w-0 flex-1 basis-60 items-start gap-2">
        <TriangleAlert aria-hidden className="size-4 shrink-0 translate-y-0.5 text-warning-text" />
        <span className="min-w-0 wrap-anywhere">{children}</span>
      </span>
      {action}
    </li>
  )
}

// PlaceText says what a place's problem means for its monitors. Until the first
// result lapses they show the last one.
function PlaceText({ place: { id, name, detail, since, monitors: all, unmeasured } }: { place: Place }) {
  const problem = sentence(detail, name)
  const link = (n: number) => (
    <Link to={placePath(id)} className={LINK}>
      {monitors(n)}
    </Link>
  )
  if (unmeasured > 0) {
    return (
      <>
        {`${problem}. `}
        {link(unmeasured)}
        {unmeasured === 1 ? " is not measured." : " are not measured."}
      </>
    )
  }
  return (
    <>
      {`${problem}${since === null ? "" : ` since ${momentText(since)}`}. Its `}
      {link(all)}
      {all === 1 ? " shows its last result." : " show their last result."}
    </>
  )
}

export interface NoticesProps {
  list: MonitorList
  admin: boolean
  onAsk: (a: Ask) => void
}

// Notices say what keeps monitors from being measured or told, each with its next
// step for an admin.
export function Notices({ list: { places, running, untold, unwarned }, admin, onAsk }: NoticesProps) {
  const troubled = places.filter((p) => p.problem !== "").sort((a, b) => b.monitors - a.monitors)
  const rest = troubled.length - NAMED
  const lost = [
    { what: "alerts", of: untold ?? 0 },
    { what: "certificate warnings", of: unwarned ?? 0 },
  ].filter((l) => l.of > 0)
  if (running && lost.length === 0 && troubled.length === 0) return null
  return (
    <ul aria-label="Notices" className="flex flex-col gap-2">
      {!running && <Notice>Checks are not running. Nothing is measured until they start again.</Notice>}
      {lost.map(({ what, of }) => (
        <Notice
          key={what}
          action={
            <Link to="/settings/notifications" className={LINK}>
              Notifications
            </Link>
          }
        >
          {`No channel takes the ${what} of ${monitors(of)}.`}
        </Notice>
      ))}
      {troubled.slice(0, NAMED).map((p) => {
        let action
        if (admin && p.problem === "module_off") {
          action = (
            <LeavingButton busy={false} size="sm" variant="outline" aria-label={`Enable monitors on ${p.name}`} onClick={() => onAsk({ kind: "enable", place: p })}>
              Enable
            </LeavingButton>
          )
        } else if (admin) {
          action = (
            <Link to={`/hosts/${encodeURIComponent(p.id)}`} className={`min-w-0 wrap-anywhere ${LINK}`}>
              {`Open ${p.name}`}
            </Link>
          )
        }
        return (
          <Notice key={p.id} action={action}>
            <PlaceText place={p} />
          </Notice>
        )
      })}
      {rest > 0 && <li className="text-sm text-muted-foreground">{`and ${rest} more ${rest === 1 ? "host" : "hosts"}`}</li>}
    </ul>
  )
}
