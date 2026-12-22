import { useEffect, useRef, useState } from "react"
import { useInfiniteQuery } from "@tanstack/react-query"
import { ChevronRight, Folder } from "lucide-react"
import { Link, useLocation, useParams, useSearchParams } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { readAction } from "@/api/client"
import { Loading, LoadError, ShowMore } from "@/components/section"
import { formatBytes, formatTime } from "@/lib/format"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { useCanOnHost } from "@/session/can"
import { backupsKey, KIND_TEXT, shortId, type Snapshot, type SnapshotEntry } from "./backups"
import { Restore, type RestoreOf } from "./restore-dialog"

interface Listing {
  path: string
  entries: SnapshotEntry[]
  cursor?: string
}

const TYPE_TEXT: Record<string, string> = { dir: "Folder", file: "File", symlink: "Link" }

function search(path: string): string {
  return path === "/" ? "" : `?path=${encodeURIComponent(path)}`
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
// the address, so Back goes to the one before.
export function SnapshotBrowser({ hostId }: { hostId: string }) {
  const { repo = "", snapshot = "" } = useParams()
  const [params] = useSearchParams()
  const { state } = useLocation() as { state: unknown }
  const path = params.get("path") ?? "/"
  const list = useInfiniteQuery({
    queryKey: backupsKey(hostId, "snapshot.ls", repo, snapshot, path),
    initialPageParam: "",
    queryFn: ({ pageParam }) => readAction<Listing>("backups.snapshot.ls", 1, { repo, snapshot, path, ...(pageParam !== "" && { cursor: pageParam }) }, hostId),
    getNextPageParam: (last) => ((last.cursor ?? "") === "" ? undefined : last.cursor),
    // A snapshot never changes.
    staleTime: Infinity,
  })
  const admin = useCanOnHost("admin")
  const [restoring, setRestoring] = useState<RestoreOf | null>(null)
  useFocusFallback(restoring !== null)
  // The followed link is gone from the new folder's list, so the path's last
  // part takes the focus.
  const here = useRef<HTMLSpanElement>(null)
  const before = useRef(path)
  useEffect(() => {
    if (before.current === path) return
    before.current = path
    here.current?.focus()
  }, [path])

  const trail = crumbs(path)
  const entries = list.data?.pages.flatMap((p) => p.entries) ?? []
  const row = rowOf(state, snapshot)
  const note = row === null ? "" : [row.plan ?? "", KIND_TEXT[row.kind], formatTime(row.time)].filter((t) => t !== "").join(", ")
  const sizeOf = (e: SnapshotEntry) => (e.type === "file" ? formatBytes(e.size) : "—")
  return (
    <div className="flex flex-col gap-4">
      <Link to={`/hosts/${encodeURIComponent(hostId)}/backups`} className="self-start text-sm underline-offset-4 hover:underline">
        Back to backups
      </Link>
      <div className="flex flex-col gap-1">
        <h2 className="text-base font-semibold" tabIndex={-1} {...{ [FALLBACK_FOCUS]: "" }}>{`Snapshot ${shortId(snapshot)}`}</h2>
        {note !== "" && <p className="text-sm wrap-anywhere text-muted-foreground">{note}</p>}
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
      {list.isPending ? (
        <Loading label="Loading the folder" />
      ) : list.data === undefined ? (
        <LoadError what="the folder" error={list.error} onRetry={() => void list.refetch()} />
      ) : entries.length === 0 ? (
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
              </TableRow>
            </TableHeader>
            <TableBody className={STACKED_BODY}>
              {entries.map((e) => (
                <TableRow key={e.name} className={STACKED_ROW}>
                  <TableCell data-label="Name" className={`max-w-[40ch] min-w-40 whitespace-normal wrap-anywhere ${STACKED_CELL}`}>
                    {e.type === "dir" ? (
                      <Link to={{ search: search(`${path === "/" ? "" : path}/${e.name}`) }} state={state} className="inline-flex items-start gap-1.5 font-mono text-xs underline-offset-4 hover:underline">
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
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {list.isFetchNextPageError && <LoadError what="more entries" error={list.error} onRetry={() => void list.fetchNextPage()} />}
      {list.hasNextPage && !list.isFetchNextPageError && <ShowMore shown={entries.length} thing="entries" busy={list.isFetchingNextPage} onMore={() => void list.fetchNextPage()} />}
      {admin && list.data !== undefined && (
        <div className="flex justify-end">
          <Button variant="outline" onClick={() => setRestoring({ repo, snapshot: row ?? { id: snapshot }, folder: path })}>
            {path === "/" ? "Restore this snapshot" : "Restore this folder"}
          </Button>
        </div>
      )}
      <Restore hostId={hostId} of={restoring} onClose={() => setRestoring(null)} />
    </div>
  )
}
