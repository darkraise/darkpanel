import { useRef, useState, type ReactNode, type RefObject } from "react"
import { Link } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { Popover, PopoverContent, PopoverTrigger } from "darkraise-ui/components/popover"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "darkraise-ui/components/tabs"
import { cn } from "darkraise-ui/lib"
import { ArrowUpRight, Info, RotateCw } from "lucide-react"
import { BusyButton } from "@/components/busy-button"
import { ReadState } from "@/components/section"
import { InfoTip } from "@/components/visual/info-tip"
import { StatusPill } from "@/components/visual/status-pill"
import { formatAgo } from "@/lib/format"
import { FALLBACK_FOCUS, useHandOver } from "@/lib/return-focus"
import { windowText } from "@/lib/update-window"
import { Can } from "@/session/can"
import { projectSearch } from "./project-link"
import { registryName } from "./registry-name"
import { attemptWords, FILTERS, OWNERS, projectStates, updatable, type Filter, type ImageState, type ImageUpdates, type NewImage, type Offer, type ProjectUpdate, type UpdateAttempt } from "./image-updates"
import type { ImageUpdatesView } from "./use-image-updates"

interface UpdatesFrameProps {
  updates: ImageUpdatesView
  filter: Filter
  onFilter: (filter: Filter) => void
  hint?: string
  // The list the filter narrows.
  children: ReactNode
}

// What makes the list a tab's panel, taken away while there are no tabs.
const NO_PANEL = { role: undefined, "aria-labelledby": undefined, tabIndex: undefined }

// UpdatesFrame shows a list under the last image check: when it was, Check
// now, and a filter by what it found. The list keeps its place in every state,
// so what has the focus in it keeps it.
export function UpdatesFrame({ updates, filter, onFilter, hint, children }: UpdatesFrameProps) {
  const { data, read, checking, check } = updates
  const checked = data !== undefined && data.checkedAt !== ""
  let bar
  if (data !== undefined) {
    bar = (
      <div className={cn("flex flex-wrap items-center justify-between gap-2", !checked && "rounded-md border border-border p-3")}>
        {checked ? (
          <TabsList aria-label="Updates filter">
            {Object.entries(FILTERS).map(([value, label]) => (
              <TabsTrigger key={value} value={value}>
                {label}
              </TabsTrigger>
            ))}
          </TabsList>
        ) : (
          <span className="text-sm">Not checked yet</span>
        )}
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <span role="status" className="text-muted-foreground">
            {checking ? "Checking, up to 5 min" : checked ? `Checked ${formatAgo(data.checkedAt).toLowerCase()}` : ""}
          </span>
          {hint !== undefined && <InfoTip label="About image updates">{hint}</InfoTip>}
          <Can need="operate">
            <BusyButton size="sm" variant="outline" busy={checking} onClick={check} {...{ [FALLBACK_FOCUS]: "" }}>
              Check now
            </BusyButton>
          </Can>
        </div>
      </div>
    )
  }
  const loading = (
    <div role="status" aria-label="Loading the image updates">
      <Skeleton className="h-8 w-full" />
    </div>
  )
  return (
    <Tabs value={filter} onValueChange={(v) => onFilter(v as Filter)} className="flex flex-col gap-4">
      <ReadState what="the image updates" read={read} loading={loading} />
      {bar}
      <TabsContent value={filter} {...(!checked && NO_PANEL)}>
        {children}
      </TabsContent>
    </Tabs>
  )
}

interface OfferProps {
  // The name of what has the image, which takes the focus of an offer that goes.
  of: RefObject<HTMLElement | null>
  onSignIn: (offer: Offer) => void
}

function OfferButton({ offer, of, onSignIn }: { offer: Offer } & OfferProps) {
  const button = useRef<HTMLButtonElement>(null)
  useHandOver(button, of)
  return (
    <Button ref={button} size="sm" variant="outline" className="h-auto py-0.5 text-start whitespace-normal wrap-anywhere" onClick={() => onSignIn(offer)}>
      {offer.words}
    </Button>
  )
}

// PerhapsSignIn keeps the sign-in that may help, and why, behind an info button. A
// tooltip would not do: the keyboard does not reach a button in one.
function PerhapsSignIn({ offer, of, onSignIn }: { offer: Offer } & OfferProps) {
  const [open, setOpen] = useState(false)
  const trigger = useRef<HTMLButtonElement>(null)
  const picked = useRef(false)
  useHandOver(trigger, of)
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" className="size-7 text-muted-foreground" aria-label={`Why the image is unknown to ${registryName(offer.registry)}`}>
          <Info aria-hidden className="size-4" />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        className="flex max-w-xs flex-col items-start gap-2 text-sm wrap-anywhere"
        onCloseAutoFocus={(e) => {
          if (picked.current) e.preventDefault()
          picked.current = false
        }}
      >
        <p>{offer.why}</p>
        <p>An image that was built on this host needs nothing.</p>
        <Can need="admin">
          <Button
            size="sm"
            variant="outline"
            onClick={() => {
              // The dialog gives the focus back to what has it now, and this button goes.
              trigger.current?.focus()
              picked.current = true
              setOpen(false)
              onSignIn(offer)
            }}
          >
            {offer.words}
          </Button>
        </Can>
      </PopoverContent>
    </Popover>
  )
}

interface ImageStateProps extends OfferProps {
  state: ImageState
  // The project whose update brings the container its new image.
  update?: string
}

// ImageStateView is how an image stands, with the sign-in that may help where its registry
// keeps it back. Once the registry is asked again, that takes the place of the offer.
export function ImageStateView({ state, update, ...offers }: ImageStateProps) {
  const { image, status, label, or, again, offer, perhaps } = state
  let next
  if (again !== undefined) next = <span className="text-xs text-muted-foreground">{again}</span>
  else if (offer !== undefined && perhaps !== true) {
    next = (
      <Can need="admin">
        <OfferButton offer={offer} {...offers} />
      </Can>
    )
  }
  return (
    <div className="flex min-w-0 flex-col items-start gap-1 wrap-anywhere @max-3xl:items-end">
      <span className="flex min-w-0 items-center gap-1">
        {image === "update_available" && update !== undefined ? (
          <Link to={projectSearch(update)} aria-label={`${label}: go to project ${update}`} className="inline-flex rounded-md underline-offset-4 hover:underline">
            <StatusPill status={status} label={label} icon={ArrowUpRight} />
          </Link>
        ) : (
          <StatusPill status={status} label={label} />
        )}
        {again === undefined && offer !== undefined && perhaps === true && <PerhapsSignIn offer={offer} {...offers} />}
      </span>
      {or !== undefined && <span className="text-xs text-muted-foreground">{or}</span>}
      {next}
    </div>
  )
}

interface ProjectUpdatesProps extends OfferProps {
  updates: ImageUpdates
  name: string
  updating: boolean
}

// ProjectUpdates is how the images of the project called name stand.
export function ProjectUpdates({ updates, name, updating, ...offers }: ProjectUpdatesProps) {
  const states = projectStates(updates, name)
  return (
    <div role="status" aria-label={`Image updates of ${name}`} className="flex flex-wrap items-start gap-2 text-sm">
      {updating && <StatusPill status="info" label="Updating" icon={RotateCw} />}
      {states.length === 0 ? "No updates" : states.map((s) => <ImageStateView key={s.label} state={s} {...offers} />)}
    </div>
  )
}

function Attempt({ attempt }: { attempt: UpdateAttempt }) {
  const [status, label] = attemptWords(attempt.result)
  return (
    <>
      <StatusPill status={status} label={label} />
      {attempt.code !== "" && <span className="font-mono text-xs wrap-anywhere">{attempt.code}</span>}
      <span className="text-xs text-muted-foreground">{formatAgo(attempt.at)}</span>
      {attempt.changeId !== "" && (
        <Link to={`/changes/${encodeURIComponent(attempt.changeId)}`} className="text-xs underline underline-offset-4">
          View change
        </Link>
      )}
    </>
  )
}

interface AutomaticUpdatesProps {
  hostId: string
  update: ProjectUpdate
  onChange: () => void
}

// AutomaticUpdates is a project's daily update window and how the last
// automatic update went. A database's window is a setting of the database.
export function AutomaticUpdates({ hostId, update, onChange }: AutomaticUpdatesProps) {
  const { project, owner, windowStart, windowEnd, windowOpen, lastAttempt } = update
  if (!updatable(update)) return null
  return (
    <div role="group" aria-label={`Automatic updates of ${project}`} className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-sm">
          <span className="font-medium">Automatic updates</span>
          {`: ${windowText(windowStart, windowEnd)}`}
        </p>
        <Can need="admin">
          {owner === "databases" ? (
            <Link to={`/hosts/${hostId}/databases`} className="text-sm underline underline-offset-4">
              {`Set in the ${OWNERS.databases.tab} tab`}
            </Link>
          ) : (
            <Button size="sm" variant="outline" aria-label={`Change automatic updates of ${project}`} onClick={onChange}>
              Change
            </Button>
          )}
        </Can>
      </div>
      {(windowOpen || lastAttempt !== null) && (
        <div className="flex flex-wrap items-center gap-2">
          {windowOpen && <StatusPill status="ok" label="Window open now" />}
          {lastAttempt !== null && <Attempt attempt={lastAttempt} />}
        </div>
      )}
    </div>
  )
}

export function NewImages({ images }: { images: NewImage[] }) {
  return (
    <ul className="flex flex-col gap-1">
      {images.map(({ service, ref, digest }) => (
        <li key={`${service} ${ref}`} className="wrap-anywhere">
          <span className="font-mono text-xs">{service}</span>
          {`: ${ref}, new image ${digest}`}
        </li>
      ))}
    </ul>
  )
}
