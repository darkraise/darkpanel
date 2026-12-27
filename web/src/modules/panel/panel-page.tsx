import { useId, useState, type FormEvent } from "react"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { RadioGroup, RadioGroupItem } from "darkraise-ui/components/radio-group"
import { Spinner } from "darkraise-ui/components/spinner"
import { Cloud, ExternalLink, Globe, Plug, Trash2 } from "lucide-react"
import { HOSTS_QUERY_KEY, listHosts } from "@/api/client"
import { Missing } from "@/components/missing"
import { Fact } from "@/components/visual/fact"
import { SectionHeader } from "@/components/visual/section-header"
import { StatTile } from "@/components/visual/stat-tile"
import { PanelChange } from "./panel-change"
import { messageOf, readExposureStatus } from "./status"
import { exposureState, panelStatusKey, type ExposureVia, type ExposureView } from "./types"

type Pending = null | { action: string; title: string; input: Record<string, unknown> }

const PORT_MIN = 1024
const PORT_MAX = 65535

const ROUTES: { value: ExposureVia; label: string; short: string }[] = [
  { value: "npm", label: "Nginx Proxy Manager", short: "NPM" },
  { value: "tunnel", label: "Cloudflare tunnel", short: "Tunnel" },
]

function routeShort(via: ExposureVia): string {
  return ROUTES.find((r) => r.value === via)?.short ?? via
}

// listenPort is the whole number typed, or null when it is not one the
// controller accepts for a listener.
function listenPort(typed: string): number | null {
  if (!/^[0-9]+$/.test(typed)) return null
  const port = Number(typed)
  return port >= PORT_MIN && port <= PORT_MAX ? port : null
}

function Exposure({ exposure, onRemove, onRepair }: { exposure: ExposureView; onRemove: () => void; onRepair: () => void }) {
  const icon = exposure.via === "tunnel" ? Cloud : Globe
  return (
    <div role="group" aria-label="Panel exposure" className="flex flex-col gap-4">
      <SectionHeader
        icon={icon}
        title={exposure.hostname}
        status={exposureState(exposure.state)}
        actions={
          <Button variant="destructive" onClick={onRemove}>
            <Trash2 aria-hidden />
            Remove exposure
          </Button>
        }
      />
      {exposure.websockets === false && (
        <Alert variant="warning" role="status">
          <AlertTitle as="h3">Terminal needs WebSocket passthrough</AlertTitle>
          <AlertDescription className="flex flex-col items-start gap-2">
            <span>Opened before Darkpanel passed WebSockets, so the console terminal cannot connect.</span>
            <Button size="sm" variant="outline" onClick={onRepair}>
              Repair
            </Button>
          </AlertDescription>
        </Alert>
      )}
      <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-4">
        <StatTile icon={icon} figure={routeShort(exposure.via)} caption="Route" />
        <StatTile icon={Plug} figure={String(exposure.port)} caption="Port" />
      </div>
      <div className="flex flex-wrap gap-1">
        {exposure.via === "tunnel" && <Fact label="Tunnel" value={exposure.tunnel ?? ""} mono />}
        <Fact label="Network" value={exposure.subnet} mono />
        <Fact label="Gateway" value={exposure.gateway} mono />
        <Fact label="Proxy" value={exposure.proxy} mono />
      </div>
    </div>
  )
}

function ExposeForm({ hostId, onPlan }: { hostId: string; onPlan: (pending: NonNullable<Pending>) => void }) {
  const base = useId()
  const [via, setVia] = useState<ExposureVia>("npm")
  const [hostname, setHostname] = useState("")
  const [tunnel, setTunnel] = useState("")
  const [portText, setPortText] = useState("")
  const port = listenPort(portText)
  const portInvalid = portText !== "" && port === null
  const [tried, setTried] = useState(false)
  const missing = hostname.trim() === "" ? "Enter a public hostname" : via === "tunnel" && tunnel.trim() === "" ? "Enter the id of the tunnel" : undefined

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    setTried(true)
    if (missing !== undefined || portInvalid) return
    const host = hostname.trim().toLowerCase()
    onPlan({
      action: "panel.exposure.add",
      title: `Expose the panel at ${host}`,
      input: {
        via,
        hostname: host,
        hostId,
        ...(via === "tunnel" && { tunnel: tunnel.trim().toLowerCase() }),
        ...(port !== null && { port }),
      },
    })
  }

  return (
    <form aria-label="Expose the panel" className="flex max-w-xl flex-col gap-4" onSubmit={submit}>
      <fieldset className="flex flex-col gap-2">
        <legend className="text-sm font-medium">Route</legend>
        <RadioGroup value={via} onValueChange={(value) => setVia(value as ExposureVia)} aria-label="Route">
          {ROUTES.map((r) => (
            <div key={r.value} className="flex items-center gap-2">
              <RadioGroupItem id={`${base}-via-${r.value}`} value={r.value} />
              <Label htmlFor={`${base}-via-${r.value}`}>{r.label}</Label>
            </div>
          ))}
        </RadioGroup>
      </fieldset>
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${base}-hostname`}>Public hostname</Label>
        <Input id={`${base}-hostname`} autoComplete="off" value={hostname} onChange={(e) => setHostname(e.target.value)} />
      </div>
      {via === "tunnel" && (
        <div className="flex flex-col gap-2">
          <Label htmlFor={`${base}-tunnel`}>Tunnel id</Label>
          <Input id={`${base}-tunnel`} autoComplete="off" value={tunnel} onChange={(e) => setTunnel(e.target.value)} />
        </div>
      )}
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${base}-port`}>Port (optional)</Label>
        <Input
          id={`${base}-port`}
          inputMode="numeric"
          autoComplete="off"
          value={portText}
          aria-invalid={portInvalid ? true : undefined}
          aria-describedby={portInvalid ? `${base}-port-help ${base}-port-error` : `${base}-port-help`}
          onChange={(e) => setPortText(e.target.value)}
        />
        <span id={`${base}-port-help`} className="text-xs text-muted-foreground">
          The port the controller serves the exposure on. Leave empty for 9443.
        </span>
        {portInvalid && (
          <span id={`${base}-port-error`} className="text-xs text-destructive-text">
            {`Enter a whole number from ${PORT_MIN} to ${PORT_MAX}.`}
          </span>
        )}
      </div>
      <Missing>{tried ? missing : undefined}</Missing>
      <div>
        <Button type="submit">Review change</Button>
      </div>
    </form>
  )
}

// PanelPage is the panel module's page of a host: the live exposure of the
// panel with its removal, or the form that exposes it. Only the controller's
// own host offers the form; the removal is offered on every host's page,
// because it does not depend on the host.
export function PanelPage({ hostId }: { hostId: string }) {
  // pending outlives the dialog's close, so its title stays while it animates closed.
  const [pending, setPending] = useState<Pending>(null)
  const [open, setOpen] = useState(false)
  const status = useQuery({ queryKey: panelStatusKey, queryFn: readExposureStatus })
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })

  function plan(next: NonNullable<Pending>) {
    setPending(next)
    setOpen(true)
  }

  function body() {
    if (status.isPending) return <Spinner aria-label="Loading the panel exposure" />
    if (status.isError) {
      return (
        <Alert variant="destructive" role="alert">
          <AlertDescription>{messageOf(status.error)}</AlertDescription>
        </Alert>
      )
    }
    const exposure = status.data.exposure
    if (status.data.exposed && exposure !== null && exposure !== undefined) {
      return (
        <Exposure
          exposure={exposure}
          onRemove={() => plan({ action: "panel.exposure.remove", title: `Remove the panel exposure at ${exposure.hostname}`, input: {} })}
          onRepair={() => plan({ action: "panel.websockets.repair", title: `Pass WebSockets at ${exposure.hostname}`, input: {} })}
        />
      )
    }
    if (hosts.isPending) return <Spinner aria-label="Loading the host" />
    if (hosts.isError) {
      return (
        <Alert variant="destructive" role="alert">
          <AlertDescription>{messageOf(hosts.error)}</AlertDescription>
        </Alert>
      )
    }
    if (hosts.data.hosts.some((h) => h.id === hostId && h.isLocal)) return <ExposeForm hostId={hostId} onPlan={plan} />
    return <p>The panel is exposed only from the controller&apos;s own host. Open that host&apos;s panel page.</p>
  }

  return (
    <div className="flex flex-col gap-6">
      <SectionHeader
        icon={ExternalLink}
        title="Panel exposure"
        status={status.data?.exposed === false ? { status: "off", label: "Not exposed" } : undefined}
        description="Publishes this panel at a hostname of yours."
      />
      {body()}
      <PanelChange
        hostId={hostId}
        action={pending?.action ?? ""}
        title={pending?.title ?? ""}
        input={open ? (pending?.input ?? null) : null}
        onClose={() => setOpen(false)}
      />
    </div>
  )
}
