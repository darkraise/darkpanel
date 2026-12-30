import { useId, useLayoutEffect, useRef, useState } from "react"
import { Link } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { Container, Lock, Play, RotateCw, SearchX, Square, Trash2, type LucideIcon } from "lucide-react"
import { ReadState, Truncated } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { StatusPill } from "@/components/visual/status-pill"
import { formatBytes } from "@/lib/format"
import { useHandOver } from "@/lib/return-focus"
import { STACKED_FRAME, WIDE_BODY, WIDE_CELL, WIDE_HEAD, WIDE_ROW, WIDE_TABLE } from "@/lib/table"
import { useCanOnHost } from "@/session/can"
import { DockerChange } from "./docker-change"
import { containerState, matches, projectUpdate, type Filter, type ImageState, type Offer } from "./image-updates"
import { NoneYet } from "./none-yet"
import { containerPill, dockerList, hasProcess, type DockerContainer, type DockerPort, type DockerUsage } from "./types"
import { ImageStateView, UpdatesFrame } from "./updates"
import type { ImageUpdatesView } from "./use-image-updates"

interface Pending {
  action: string
  title: string
  container: string
}

// The request whose dialog has closed, kept until the read that the close
// started has landed, with the query's dataUpdatedAt at the close.
interface Closed {
  pending: Pending
  updatedAt: number
}

function portText(p: DockerPort): string {
  const target = `${p.privatePort}/${p.proto}`
  return p.publicPort ? `${p.publicPort}→${target}` : target
}

function ports(list: DockerPort[]): string {
  const texts = [...new Set(list.map(portText))]
  return texts.length === 0 ? "—" : texts.join(", ")
}

function project(c: DockerContainer): string {
  if (!c.project) return ""
  return c.service ? `${c.project} / ${c.service}` : c.project
}

function usage(u: DockerUsage | undefined): string {
  if (!u) return "—"
  return `${u.cpuPercent.toFixed(1)}% · ${formatBytes(u.memUsage)} / ${formatBytes(u.memLimit)}`
}

// Docker's list has the id of an image whose tag has moved to another one.
const IMAGE_ID = /^(sha256:)?[0-9a-f]{12,64}$/

// holds says whether a container is one that wanted, in lower case, looks for.
const holds = (c: DockerContainer, image: string, wanted: string) => [c.name, project(c), image].some((text) => text.toLowerCase().includes(wanted))

// With the side menu open a laptop has room for the buttons only beside narrower columns.
const NAMES = "min-w-0 @max-5xl:max-w-32 @max-[59.5rem]:max-w-none"
const WORDS = "whitespace-normal @max-6xl:min-w-40"

interface ContainerRowProps {
  container: DockerContainer
  imageName: string
  // Undefined while the image updates load, null when they cannot be read.
  image: ImageState | undefined | null
  // The project whose update brings it another image, if one does.
  update?: string
  operator: boolean
  onChange: (p: Pending) => void
  onSignIn: (offer: Offer) => void
}

function ContainerRow({ container: c, imageName, image, update, operator, onChange, onSignIn }: ContainerRowProps) {
  const name = useRef<HTMLAnchorElement>(null)
  // A check can take the row out of the list that the filter leaves.
  const row = useRef<HTMLTableRowElement>(null)
  useHandOver(row)
  const running = hasProcess(c)
  const owned = c.owner !== undefined && c.owner !== ""
  const act = (verb: string, action: string, Icon: LucideIcon) => {
    const label = `${verb} ${c.name}`
    return (
      <Button
        size="sm"
        variant="outline"
        aria-label={label}
        title={label}
        disabled={owned || (verb === "Remove" && running)}
        onClick={() => onChange({ action, title: label, container: c.id })}
      >
        <Icon aria-hidden />
        {/* The table has no room for the words; a card does. */}
        <span className="hidden @max-[59.5rem]:inline">{verb}</span>
      </Button>
    )
  }
  return (
    <TableRow ref={row} data-container={c.id} className={WIDE_ROW}>
      <TableCell data-label="Name" className={WIDE_CELL}>
        <div className={`flex flex-col items-start gap-0.5 @max-[59.5rem]:items-end ${NAMES}`}>
          <Link ref={name} to={`containers/${encodeURIComponent(c.id)}`} className="max-w-full underline underline-offset-4">
            <Truncated text={c.name} width="22ch" />
          </Link>
          {project(c) !== "" && (
            <span className="max-w-full text-xs text-muted-foreground">
              <Truncated text={project(c)} width="24ch" />
            </span>
          )}
          {owned ? (
            <Badge variant="secondary" size="sm">
              <Lock aria-hidden className="size-3" />
              owned by {c.owner}
            </Badge>
          ) : null}
        </div>
      </TableCell>
      <TableCell data-label="Image" className={WIDE_CELL}>
        <span className={`block font-mono text-xs ${NAMES}`}>
          <Truncated text={imageName} width="24ch" />
        </span>
      </TableCell>
      <TableCell data-label="Updates" className={`min-w-54 @max-[59.5rem]:*:items-end ${WORDS} ${WIDE_CELL}`}>
        {image === undefined ? <Skeleton className="h-5 w-24" /> : image === null ? "—" : <ImageStateView state={image} of={name} update={update} onSignIn={onSignIn} />}
      </TableCell>
      <TableCell data-label="State" className={WIDE_CELL}>
        <span title={c.status} className="inline-flex">
          <StatusPill {...containerPill(c.state, c.health)} />
        </span>
      </TableCell>
      <TableCell data-label="Ports" className={`min-w-28 whitespace-normal ${WIDE_CELL}`}>
        {ports(c.ports)}
      </TableCell>
      <TableCell data-label="Usage" className={`min-w-28 whitespace-normal ${WIDE_CELL}`}>
        {usage(c.usage)}
      </TableCell>
      {operator && (
        <TableCell className={WIDE_CELL}>
          <div className="flex gap-1 @max-[59.5rem]:flex-wrap @max-[59.5rem]:gap-2">
            {running ? (
              <>
                {act("Stop", "docker.container.stop", Square)}
                {act("Restart", "docker.container.restart", RotateCw)}
              </>
            ) : (
              act("Start", "docker.container.start", Play)
            )}
            {act("Remove", "docker.container.remove", Trash2)}
          </div>
        </TableCell>
      )}
    </TableRow>
  )
}

const NO_MATCH: Record<Filter, string> = { all: "No containers", update_available: "No container has an update", unknown: "Every image could be checked" }

interface ContainersTabProps {
  hostId: string
  updates: ImageUpdatesView
  onSignIn: (offer: Offer) => void
}

// ContainersTab lists the host's Docker containers with the state of their
// images, and starts, stops, restarts or removes one through the change dialog.
export function ContainersTab({ hostId, updates, onSignIn }: ContainersTabProps) {
  const operator = useCanOnHost("operate")
  const [pending, setPending] = useState<Pending | null>(null)
  const [filter, setFilter] = useState<Filter>("all")
  const [typed, setTyped] = useState("")
  const search = useId()
  const group = useRef<HTMLDivElement>(null)
  const closed = useRef<Closed | null>(null)
  const query = useQuery(dockerList<{ containers: DockerContainer[] }>(hostId, "containers"))

  // The dialog gives focus back to its trigger, but the read that follows a
  // change can remove that trigger (a stopped container has no Stop, a
  // removed one has no row) and drop focus to the page body. A layout effect
  // moves it before the browser paints a frame without focus. Only focus
  // that fell to the body moves: a read that lands late, after a failed one,
  // must not pull focus from where the user has since put it.
  useLayoutEffect(() => {
    const last = closed.current
    const root = group.current
    if (last === null || last.updatedAt === query.dataUpdatedAt) return
    closed.current = null
    if (root === null || (document.activeElement !== null && document.activeElement !== document.body)) return
    const row = Array.from(root.querySelectorAll<HTMLElement>("[data-container]")).find((r) => r.dataset.container === last.pending.container)
    const actions = Array.from(row?.querySelectorAll<HTMLButtonElement>("button") ?? []).filter((b) => !b.disabled)
    const target = actions.find((b) => b.getAttribute("aria-label") === last.pending.title) ?? actions[0] ?? root
    target.focus()
  }, [query.dataUpdatedAt])

  const containers = query.data?.containers ?? []
  const { data } = updates
  const imageOf = (name: string) => (data === undefined ? (updates.read.isFetched ? null : undefined) : containerState(data, name))
  const nameOf = (c: DockerContainer) => (IMAGE_ID.test(c.image) && data?.containers.find((u) => u.name === c.name)?.ref) || c.image
  const wanted = typed.trim().toLowerCase()
  const shown = containers.filter((c) => (data === undefined || matches(filter, [containerState(data, c.name)])) && holds(c, nameOf(c), wanted))
  let list
  if (query.data?.containers.length === 0) list = <NoneYet hostId={hostId} title={NO_MATCH.all} />
  else if (query.data !== undefined) {
    list = (
      <UpdatesFrame updates={updates} filter={filter} onFilter={setFilter} hint="An update leads to its project's Update button. Recreate any other container yourself.">
        {shown.length === 0 ? (
          wanted === "" ? <Empty icon={Container} title={NO_MATCH[filter]} /> : <Empty icon={SearchX} title={`No container matches ${typed.trim()}`} />
        ) : (
          <div className={STACKED_FRAME}>
            <Table aria-label="Docker containers" className={WIDE_TABLE}>
              <TableHeader className={WIDE_HEAD}>
                <TableRow>
                  <TableHead>Name and project</TableHead>
                  <TableHead>Image</TableHead>
                  <TableHead>Updates</TableHead>
                  <TableHead>State</TableHead>
                  <TableHead>Ports</TableHead>
                  <TableHead>Usage</TableHead>
                  {operator && (
                    <TableHead>
                      <span className="sr-only">Actions</span>
                    </TableHead>
                  )}
                </TableRow>
              </TableHeader>
              <TableBody className={WIDE_BODY}>
                {shown.map((c) => (
                  <ContainerRow key={c.id} container={c} imageName={nameOf(c)} image={imageOf(c.name)} update={data !== undefined && c.project !== undefined && projectUpdate(data, c.project)?.updateAvailable === true ? c.project : undefined} operator={operator} onChange={setPending} onSignIn={onSignIn} />
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </UpdatesFrame>
    )
  }
  return (
    <div ref={group} role="group" aria-label="Containers" tabIndex={-1} className="flex flex-col gap-4">
      <ReadState what="the containers" read={query} />
      {containers.length > 0 && (
        <div role="search" aria-label="Containers" className="flex flex-col gap-2 pt-2 sm:max-w-xs">
          <Label htmlFor={search}>Find a container</Label>
          <Input id={search} autoComplete="off" spellCheck={false} value={typed} onChange={(e) => setTyped(e.target.value)} />
        </div>
      )}
      {list}
      {pending ? (
        <DockerChange
          hostId={hostId}
          action={pending.action}
          title={pending.title}
          input={{ container: pending.container }}
          onClose={() => {
            closed.current = { pending, updatedAt: query.dataUpdatedAt }
            setPending(null)
          }}
        />
      ) : null}
    </div>
  )
}
