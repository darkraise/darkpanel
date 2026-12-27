import { useState } from "react"
import { Router } from "lucide-react"
import { Link, useNavigate } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { toast } from "darkraise-ui/components/sonner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { ReadState, Truncated } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { usePageTitle } from "@/lib/page-title"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { DeployDialog } from "./deploy-dialog"
import { asSentences, deleteDataOf, devicesText, dockerAnswers, hostPath, keptName, serverPath, useHosts, useServerReviews, useServers, when } from "./headscale"
import { News, ReviewServer } from "./parts"
import { frozen, stateOf, type State } from "./states"
import type { Server } from "./types"

const KEPT: State = { status: "off", label: "Kept data", line: "" }

interface Row {
  server: Server
  state: State
  // Whether nothing can be changed there now.
  still: boolean
}

interface ServersTableProps {
  rows: Row[]
  onUse: (server: Server) => void
  onDelete: (server: Server) => void
}

function ServerName({ server }: { server: Server }) {
  if (!server.deployed) return <Truncated text={`Data of ${keptName(server)}, kept`} width="34ch" />
  return (
    <div className="flex min-w-0 flex-col @max-3xl:items-end">
      <Link to={serverPath(server.hostId)} className="max-w-full min-w-0 underline-offset-4 hover:underline">
        <Truncated text={server.domain} width="34ch" />
      </Link>
      {!server.recorded && <span className="text-xs font-normal text-muted-foreground">Not deployed by this controller</span>}
    </div>
  )
}

function ServersTable({ rows, onUse, onDelete }: ServersTableProps) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Servers" ref={focusableScroller("Servers table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Server</TableHead>
            <TableHead>Host</TableHead>
            <TableHead>State</TableHead>
            <TableHead>Devices</TableHead>
            <TableHead>Version</TableHead>
            <TableHead>Checked</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {rows.map(({ server, state, still }) => (
            <TableRow key={server.hostId} className={STACKED_ROW}>
              <TableCell data-label="Server" className={`h-auto py-1 font-medium ${STACKED_CELL}`}>
                <ServerName server={server} />
              </TableCell>
              <TableCell data-label="Host" className={STACKED_CELL}>
                <Link to={hostPath(server.hostId)} className="underline-offset-4 hover:underline">
                  <Truncated text={server.host} width="24ch" />
                </Link>
              </TableCell>
              <TableCell data-label="State" className={`h-auto min-w-48 py-1 whitespace-normal ${STACKED_CELL}`}>
                <div className="flex min-w-0 flex-col items-start gap-1 @max-3xl:items-end">
                  <StatusPill status={state.status} label={state.label} />
                  {[state.line, server.online ? asSentences(server.error) : ""]
                    .filter((line) => line !== "")
                    .map((line) => (
                      <span key={line} className="max-w-[52ch] text-xs wrap-anywhere text-muted-foreground @max-3xl:text-right">
                        {line}
                      </span>
                    ))}
                </div>
              </TableCell>
              <TableCell data-label="Devices" className={`whitespace-nowrap tabular-nums ${STACKED_CELL}`}>
                {devicesText(server)}
              </TableCell>
              <TableCell data-label="Version" className={STACKED_CELL}>
                <span className="inline-flex flex-wrap items-center gap-2 @max-3xl:justify-end">
                  <span className="font-mono text-xs">{server.version === "" ? "—" : server.version}</span>
                  {server.updateAvailable !== "" && <StatusPill status="info" label={`${server.updateAvailable} available`} />}
                </span>
              </TableCell>
              <TableCell data-label="Checked" className={`whitespace-nowrap tabular-nums ${STACKED_CELL}`}>
                {server.checkedAt === null ? "Never" : when(server.checkedAt)}
              </TableCell>
              <TableCell className={server.deployed ? "@max-3xl:hidden" : `h-auto py-1 ${STACKED_CELL}`}>
                {!server.deployed && (
                  <div className="flex w-full justify-end gap-2">
                    <Button size="sm" variant="outline" disabled={still} aria-label={`Use it: data of ${keptName(server)}`} onClick={() => onUse(server)}>
                      Use it
                    </Button>
                    <Button className="text-destructive-text" size="sm" variant="outline" disabled={still} aria-label={`Delete data of ${keptName(server)}`} onClick={() => onDelete(server)}>
                      Delete data
                    </Button>
                  </div>
                )}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

export function ServersPage() {
  usePageTitle("Headscale")
  const navigate = useNavigate()
  const list = useServers()
  const hosts = useHosts()
  // The dialog that deploys, and the host whose kept data it was opened for.
  const [deploying, setDeploying] = useState<{ from?: Server } | null>(null)
  const reviews = useServerReviews(() => setDeploying(null))
  useFocusFallback(deploying !== null || reviews.review !== null)

  const rows = (list.data?.servers ?? []).map((server): Row => {
    const docker = dockerAnswers(hosts.data?.hosts.find((h) => h.id === server.hostId))
    const state = stateOf(server, { docker })
    const still = frozen(server, { docker })
    return { server, state: server.deployed || still ? state : KEPT, still }
  })
  const empty = list.data !== undefined && rows.length === 0
  const deploy = (
    <Button {...{ [FALLBACK_FOCUS]: "" }} onClick={() => setDeploying({})}>
      Deploy server
    </Button>
  )
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader level={1} icon={Router} title="Headscale" description="A private network for your hosts and devices, run by you." actions={empty ? undefined : deploy} />
      <div className="flex flex-col gap-4">
        <ReadState what="the servers" read={list} />
        {empty && (
          <Empty
            icon={Router}
            heading="Server list"
            title="No Headscale server"
            description="Deploy one to give your hosts a private network without a Tailscale account."
            action={deploy}
          />
        )}
        {rows.length > 0 && <ServersTable rows={rows} onUse={(from) => setDeploying({ from })} onDelete={(server) => reviews.open(deleteDataOf(server))} />}
        {list.data !== undefined && <News lines={rows.map(({ server, state }) => `${server.deployed ? server.domain : server.host}: ${state.label}`)} />}
      </div>
      {deploying !== null && (
        <DeployDialog
          servers={list.data?.servers}
          from={deploying.from}
          hidden={reviews.review !== null}
          onCancel={() => setDeploying(null)}
          onReview={(review) =>
            reviews.open({
              ...review,
              next: () => {
                toast.success(review.done)
                void navigate(serverPath(review.hostId))
              },
            })
          }
        />
      )}
      <ReviewServer reviews={reviews} />
    </div>
  )
}
