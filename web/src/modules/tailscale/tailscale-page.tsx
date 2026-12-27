import { useState, type ReactNode } from "react"
import { Link } from "react-router"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { Spinner } from "darkraise-ui/components/spinner"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "darkraise-ui/components/tabs"
import { Network } from "lucide-react"
import { ApiError, errorMessage, readResource } from "@/api/client"
import { TextField } from "@/components/form-dialog"
import { Empty } from "@/components/visual/empty"
import { SectionHeader } from "@/components/visual/section-header"
import type { Status } from "@/components/visual/status"
import { tailscaleState } from "@/lib/not-installed"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import { AddHost } from "@/modules/headscale/add-host"
import { useServers } from "@/modules/headscale/headscale"
import { TailnetChange } from "@/modules/tailnet/tailnet-change"
import { LatencyPanel } from "./latency-panel"
import { NodeControls } from "./node-controls"
import { InstallTailscale, PackagePanel } from "./package-panel"
import { PeersTable } from "./peers-table"
import { PrefsForm } from "./prefs-form"
import { StatusPanel } from "./status-panel"
import { backendPill, TAILSCALE_MODULE, type TailscaleStatus } from "./types"
import { useCanOnHost } from "@/session/can"

const TAG = /^tag:[a-z0-9][a-z0-9-]{0,62}$/

function parseTags(text: string): string[] {
  return text
    .split(",")
    .map((tag) => tag.trim())
    .filter((tag) => tag !== "")
}

// JoinControl joins the host to the tailnet of the account. It installs Tailscale first where
// the host has none.
function JoinControl({ hostId, install }: { hostId: string; install: boolean }) {
  const client = useQueryClient()
  const [text, setText] = useState("")
  const [tried, setTried] = useState(false)
  const [input, setInput] = useState<Record<string, unknown> | null>(null)
  const tags = parseTags(text)
  const wrong = tags.find((tag) => !TAG.test(tag))
  const error = tags.length === 0 ? "Enter a tag, such as tag:server" : wrong !== undefined ? `Write ${wrong} as tag:name, in lower case letters, digits and hyphens` : undefined
  return (
    <>
      <form
        aria-label="Join the tailnet"
        className="flex max-w-md flex-col items-start gap-3"
        noValidate
        onSubmit={(e) => {
          e.preventDefault()
          setTried(true)
          if (error === undefined) setInput(install ? { hostId, tags, install: true } : { hostId, tags })
        }}
      >
        <div className="w-full">
          <TextField id="tailscale-join-tags" label="Tags for this host" value={text} error={tried ? error : undefined} note="Each tag begins with tag:, such as tag:server, tag:web" onChange={setText} />
        </div>
        <Button type="submit" variant="outline">
          {install ? "Install and join" : "Join tailnet"}
        </Button>
      </form>
      <TailnetChange
        action="tailnet.node.join"
        title="Join the tailnet"
        input={input}
        onClose={() => {
          setInput(null)
          void client.invalidateQueries({ queryKey: ["resource", hostId] })
        }}
      />
    </>
  )
}

// ABSENT is what the page says of a host whose tailscaled does not answer, by what is known
// of the reason. The host's page uses the same words.
const ABSENT: Record<ReturnType<typeof tailscaleState>, { status: Status; label: string; title: string; description: string }> = {
  missing: { status: "off", label: "Not installed", title: "Tailscale is not installed", description: "It joins this host to a private network." },
  stopped: { status: "warn", label: "Not running", title: "Tailscale does not run", description: "Its service tailscaled does not answer on this host." },
  unknown: { status: "off", label: "Not installed or not running", title: "Tailscale does not answer", description: "It is not installed on this host, or its service does not run." },
}

function Absent({ hostId, detail, join }: { hostId: string; detail: string; join: ReactNode }) {
  const operate = useCanOnHost("operate")
  const admin = useCanOnHost("admin")
  const state = tailscaleState(detail)
  const { status, label, title, description } = ABSENT[state]
  const start = (
    <Button asChild>
      <Link to={`/hosts/${encodeURIComponent(hostId)}/services?q=tailscaled`}>Open its service</Link>
    </Button>
  )
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader icon={Network} title="Tailscale" status={{ status, label }} />
      <Empty icon={Network} title={title} description={description} action={state === "stopped" ? start : operate ? <InstallTailscale hostId={hostId} /> : undefined} />
      {state !== "stopped" && (admin || join !== false) && (
        <Card>
          <CardHeader>
            <CardTitle>Install and join in one step</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {admin && <JoinControl hostId={hostId} install />}
            {join}
          </CardContent>
        </Card>
      )}
    </div>
  )
}

// NodeTabs is what the tab shows. join stands beside the join of the tailnet, on a host that is
// not signed in.
function NodeTabs({ hostId, join }: { hostId: string; join: ReactNode }) {
  const operate = useCanOnHost("operate")
  const admin = useCanOnHost("admin")
  const query = useQuery({
    queryKey: ["resource", hostId, "tailscale.status"],
    queryFn: () => readResource<TailscaleStatus>(hostId, TAILSCALE_MODULE, "status"),
  })

  if (query.isPending) return <Spinner aria-label="Loading Tailscale" />
  if (query.isError) {
    const error = query.error
    const message = error instanceof ApiError ? errorMessage(error) : error.message
    if (error instanceof ApiError && error.code === "tailscale.unavailable") {
      return <Absent hostId={hostId} detail={error.message} join={join} />
    }
    return (
      <div className="flex flex-col gap-4">
        <SectionHeader icon={Network} title="Tailscale" />
        <Alert variant="destructive" role="alert">
          <AlertDescription>{message}</AlertDescription>
        </Alert>
      </div>
    )
  }

  const status = query.data
  return (
    <div className="flex flex-col gap-4">
      <SectionHeader icon={Network} title="Tailscale" status={backendPill(status.backendState)} />
      {status.self === null && admin && <JoinControl hostId={hostId} install={false} />}
      {status.self === null && join}
      <Tabs defaultValue="status">
        <TabsList aria-label="Tailscale">
          {/* It takes the focus when a join has taken its button away. */}
          <TabsTrigger value="status" {...{ [FALLBACK_FOCUS]: "" }}>
            Status
          </TabsTrigger>
          <TabsTrigger value="latency">Latency</TabsTrigger>
          {operate && <TabsTrigger value="preferences">Preferences</TabsTrigger>}
          {operate && <TabsTrigger value="package">Package</TabsTrigger>}
        </TabsList>
        <TabsContent value="status">
          <div className="flex flex-col gap-4">
            <StatusPanel hostId={hostId} />
            <PeersTable peers={status.peers} />
          </div>
        </TabsContent>
        <TabsContent value="latency">
          <LatencyPanel hostId={hostId} />
        </TabsContent>
        {operate && (
          <TabsContent value="preferences">
            <div className="flex flex-col gap-4">
              <PrefsForm hostId={hostId} status={status} prefs={status.prefs ?? {}} />
              <NodeControls hostId={hostId} status={status} />
            </div>
          </TabsContent>
        )}
        {operate && (
          <TabsContent value="package">
            <PackagePanel hostId={hostId} />
          </TabsContent>
        )}
      </Tabs>
    </div>
  )
}

// TailscalePage is /hosts/:hostId/tailscale: the node's status, peers,
// latency, preferences and package, and the joins when it is on no tailnet. A
// Headscale server that this controller did not deploy is not offered.
export function TailscalePage({ hostId }: { hostId: string }) {
  const list = useServers(useCanOnHost("admin"))
  const servers = (list.data?.servers ?? []).filter((s) => s.deployed && s.recorded)
  const [joining, setJoining] = useState(false)
  const join = servers.length > 0 && (
    <Button variant="outline" className="self-start" {...{ [FALLBACK_FOCUS]: "" }} onClick={() => setJoining(true)}>
      {servers.length === 1 ? `Join ${servers[0]!.domain}` : "Join a Headscale network"}
    </Button>
  )
  return (
    <>
      <NodeTabs hostId={hostId} join={join} />
      {/* Beside the node, which shows something else once the host has joined. */}
      {servers.length > 0 && <AddHost open={joining} servers={servers} hostId={hostId} onClose={() => setJoining(false)} />}
    </>
  )
}
