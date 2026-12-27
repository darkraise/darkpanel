import { useEffect, useRef, useState } from "react"
import { useInfiniteQuery, useQuery, useQueryClient, type InfiniteData } from "@tanstack/react-query"
import { ChevronRight, DatabaseBackup, Folder } from "lucide-react"
import { Link, useLocation, useParams, useSearchParams } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { readAction } from "@/api/client"
import { MorePages, ReadState } from "@/components/section"
import { SectionHeader } from "@/components/visual/section-header"
import { formatBytes, formatTime } from "@/lib/format"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { useCanOnHost } from "@/session/can"
import { backupsKey, KIND_TEXT, shortId, sourceName, type Snapshot, type SnapshotEntry } from "./backups"
import { Restore, type RestoreOf } from "./restore-dialog"

interface Listing {
  path: string
  entries: SnapshotEntry[]
  cursor?: string
}

const TYPE_TEXT: Record<string, string> = { dir: "Folder", file: "File", symlink: "Link" }

const search = (path: string) => `?path=${encodeURIComponent(path)}`
const childOf = (path: string, name: string) => `${path === "/" ? "" : path}/${name}`

const DOCKER_VOLUMES = "/var/lib/docker/volumes"

// sourceOf is where to look for what the snapshot holds, and the folder that its plan
// names, if it is one: above it there is only the way to it.
function sourceOf(s: Snapshot | null): { from: string; until?: string } {
  if (s === null) return { from: "/" }
  if (s.kind === "volume") return { from: `${DOCKER_VOLUMES}/${sourceName(s)}` }
  const sources = s.source.split(", ")
  if (sources.some((p) => !p.startsWith("/"))) return { from: "/" }
  // A source can be a file, which only the folder above it lists.
  const [first = [], ...others] = sources.map((p) => p.split("/").slice(1, -1))
  const shared = first.filter((_, i) => others.every((o) => first.slice(0, i + 1).join("/") === o.slice(0, i + 1).join("/")))
  return { from: `/${shared.join("/")}`, until: others.length === 0 ? s.source : undefined }
}

// startOf is the first folder of a snapshot with more in it than the way to the next one.
async function startOf(row: Snapshot | null, list: (path: string) => Promise<Listing>): Promise<string> {
  const { from, until } = sourceOf(row)
  const guessed = from === "/" ? null : await list(from).catch(() => null)
  const right = guessed !== null && guessed.entries.length > 0
  let path = right ? from : "/"
  let { entries, cursor = "" } = right ? guessed : await list(path)
  while (path !== until && cursor === "" && entries.length === 1 && entries[0]!.type === "dir") {
    path = childOf(path, entries[0]!.name)
    ;({ entries, cursor = "" } = await list(path))
  }
  return path
}

// crumbs are the folders from the snapshot's root down to path.
function crumbs(path: string): { name: string; path: string }[] {
  const parts = path.split("/").filter((p) => p !== "")
  return [{ name: "/", path: "/" }, ...parts.map((name, i) => ({ name, path: `/${parts.slice(0, i + 1).join("/")}` }))]
}

// rowOf is the snapshot's row as the tab's link hands it over; a page opened by
// its address has none, and the listing says nothing of the snapshot itself.
function rowOf(state: unknown, id: string): Snapshot | null {
  const s = state as Snapshot | null
  return s !== null && typeof s === "object" && s.id === id ? s : null
}

// SnapshotBrowser lists one folder of a snapshot at a time; the folder is in
// the address, so Back goes to the one before. Without one it is where startOf leads.
export function SnapshotBrowser({ hostId }: { hostId: string }) {
  const { repo = "", snapshot = "" } = useParams()
  const [params] = useSearchParams()
  const { state } = useLocation() as { state: unknown }
  const row = rowOf(state, snapshot)
  const client = useQueryClient()
  const keyOf = (folder: string) => backupsKey(hostId, "snapshot.ls", repo, snapshot, folder)
  const read = (folder: string, cursor = "") => readAction<Listing>("backups.snapshot.ls", 1, { repo, snapshot, path: folder, ...(cursor !== "" && { cursor }) }, hostId)
  const asked = params.get("path")
  const start = useQuery({
    queryKey: backupsKey(hostId, "snapshot.start", repo, snapshot),
    queryFn: () =>
      startOf(row, async (folder) => {
        const page = await read(folder)
        client.setQueryData<InfiniteData<Listing, string>>(keyOf(folder), { pages: [page], pageParams: [""] })
        return page
      }),
    enabled: asked === null,
    staleTime: Infinity,
  })
  const found = asked ?? start.data
  const path = found ?? "/"
  const list = useInfiniteQuery({
    queryKey: keyOf(path),
    initialPageParam: "",
    queryFn: ({ pageParam }) => read(path, pageParam),
    getNextPageParam: (last) => ((last.cursor ?? "") === "" ? undefined : last.cursor),
    // A snapshot never changes.
    staleTime: Infinity,
    enabled: found !== undefined,
  })
  const pages = found === undefined ? undefined : list.data?.pages
  const admin = useCanOnHost("admin")
  const [restoring, setRestoring] = useState<RestoreOf | null>(null)
  useFocusFallback(restoring !== null)
  // The followed link is gone from the new folder's list, so the path's last
  // part takes the focus.
  const here = useRef<HTMLSpanElement>(null)
  const before = useRef(found)
  useEffect(() => {
    if (before.current === found) return
    if (before.current !== undefined) here.current?.focus()
    before.current = found
  }, [found])

  const trail = crumbs(path)
  const entries = pages?.flatMap((p) => p.entries) ?? []
  const note = row === null ? "" : [row.plan ?? "", KIND_TEXT[row.kind], formatTime(row.time)].filter((t) => t !== "").join(", ")
  const title = `Snapshot ${shortId(snapshot)}`
  const restore = (folder: string) => setRestoring({ repo, snapshot: row ?? { id: snapshot }, folder })
  const sizeOf = (e: SnapshotEntry) => (e.type === "file" ? formatBytes(e.size) : "—")
  return (
    <div className="flex flex-col gap-6">
      <div role="group" aria-label={title} tabIndex={-1} className="rounded-md outline-none" {...{ [FALLBACK_FOCUS]: "" }}>
        <SectionHeader
          icon={DatabaseBackup}
          title={title}
          status={row?.incomplete === true ? { status: "warn", label: "Incomplete" } : undefined}
          description={note === "" ? undefined : note}
          breadcrumbs={[{ label: "Backups", to: `/hosts/${encodeURIComponent(hostId)}/backups` }]}
        />
      </div>
      <nav aria-label="Path" className="flex flex-wrap items-center gap-1 font-mono text-sm">
        {trail.map((c, i) => (
          <span key={c.path} className="flex min-w-0 items-center gap-1">
            {i > 0 && <ChevronRight aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />}
            {i === trail.length - 1 ? (
              <span ref={here} tabIndex={-1} aria-current="page" className="rounded-sm px-1 wrap-anywhere outline-none focus-visible:ring-2 focus-visible:ring-ring">
                {c.name}
              </span>
            ) : (
              <Button asChild size="sm" variant="ghost" className="h-auto min-w-0 py-1 whitespace-normal">
                <Link to={{ search: search(c.path) }} state={state} aria-label={c.path === "/" ? "/ (the snapshot's root)" : undefined} className="wrap-anywhere">
                  {c.name}
                </Link>
              </Button>
            )}
          </span>
        ))}
      </nav>
      <ReadState what="the folder" read={found === undefined ? start : list} />
      {pages === undefined ? null : entries.length === 0 ? (
        <p className="text-sm text-muted-foreground">This folder is empty.</p>
      ) : (
        <div className={STACKED_FRAME}>
          <Table aria-label="Folder entries" ref={focusableScroller("Folder entries table")} className={STACKED_TABLE}>
            <TableHeader className={STACKED_HEAD}>
              <TableRow>
                <TableHead>Name</TableHead>
                <TableHead>Type</TableHead>
                <TableHead>Size</TableHead>
                <TableHead>Modified</TableHead>
                {admin && (
                  <TableHead>
                    <span className="sr-only">Actions</span>
                  </TableHead>
                )}
              </TableRow>
            </TableHeader>
            <TableBody className={STACKED_BODY}>
              {entries.map((e) => (
                <TableRow key={e.name} className={STACKED_ROW}>
                  <TableCell data-label="Name" className={`max-w-[40ch] min-w-40 whitespace-normal wrap-anywhere ${STACKED_CELL}`}>
                    {e.type === "dir" ? (
                      <Link to={{ search: search(childOf(path, e.name)) }} state={state} className="inline-flex items-start gap-1.5 font-mono text-xs underline-offset-4 hover:underline">
                        <Folder aria-hidden className="size-3.5 shrink-0 translate-y-0.5 text-muted-foreground" />
                        {`${e.name}/`}
                      </Link>
                    ) : (
                      <span className="font-mono text-xs">{e.name}</span>
                    )}
                  </TableCell>
                  <TableCell data-label="Type" className={STACKED_CELL}>
                    {TYPE_TEXT[e.type] ?? "Other"}
                  </TableCell>
                  <TableCell data-label="Size" className={STACKED_CELL}>
                    {sizeOf(e)}
                  </TableCell>
                  <TableCell data-label="Modified" className={`whitespace-nowrap ${STACKED_CELL}`}>
                    {formatTime(e.mtime)}
                  </TableCell>
                  {admin && (
                    <TableCell className={STACKED_CELL}>
                      <div className="flex w-full justify-end">
                        <Button size="sm" variant="outline" aria-label={`Restore ${e.name}`} onClick={() => restore(childOf(path, e.name))}>
                          Restore
                        </Button>
                      </div>
                    </TableCell>
                  )}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      <MorePages shown={entries.length} thing="entries" list={list} />
      {admin && pages !== undefined && (
        <div className="flex justify-end">
          <Button variant="outline" onClick={() => restore(path)}>
            {path === "/" ? "Restore this snapshot" : "Restore this folder"}
          </Button>
        </div>
      )}
      <Restore hostId={hostId} of={restoring} onClose={() => setRestoring(null)} />
    </div>
  )
}
