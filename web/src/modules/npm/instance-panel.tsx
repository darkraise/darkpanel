import { useId, useState, type ReactNode } from "react"
import { Link } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Spinner } from "darkraise-ui/components/spinner"
import { CircleArrowUp, Globe, ShieldAlert } from "lucide-react"
import { FormDialog, TextField } from "@/components/form-dialog"
import { HOSTS_QUERY_KEY, listHosts, readResource, request } from "@/api/client"
import type { Host, ModuleState } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { CommandBlock } from "@/components/command-block"
import { NotInstalled } from "@/components/visual/empty"
import { Fact } from "@/components/visual/fact"
import { ResourceCard } from "@/components/visual/resource-card"
import { StatusPill } from "@/components/visual/status-pill"
import { isNotInstalled } from "@/lib/not-installed"
import { InstallUfw } from "@/modules/firewall/ufw-missing"
import { dockerQueryKey, FIREWALL_MODULE, statusQueryKey, type DockerStatus, type FirewallStatus } from "@/modules/firewall/types"
import { NpmChange, NpmControllerChange } from "./npm-change"
import { messageOf, readInstanceStatus } from "./status"
import { NPM_DEPLOY_PUBLIC_VERSION, npmKey, type AdminPassword, type InstanceStatus } from "./types"
import { Can, useCanOnHost } from "@/session/can"

type Pending = null | { scope: "host" | "controller"; action: string; version?: number; title: string; input: Record<string, unknown> }

type PlanChange = (pending: NonNullable<Pending>) => void

const ACCESS_LIST_ID = /^[1-9][0-9]*$/

function isAdminPassword(v: unknown): v is AdminPassword {
  return typeof v === "object" && v !== null && typeof (v as AdminPassword).email === "string" && typeof (v as AdminPassword).password === "string"
}

interface PortsNoteProps {
  hostId: string
  integration: boolean
  firewall: boolean
  docker: DockerStatus
  status: FirewallStatus
}

// PortsNote says who opens the instance's ports 80 and 443.
export function PortsNote({ hostId, integration, firewall, docker, status }: PortsNoteProps) {
  return (
    <div className="flex flex-col gap-1 text-sm text-muted-foreground">
      {integration ? (
        <p>The Docker firewall integration is on: ports 80 and 443 are opened for the NPM container.</p>
      ) : (
        <>
          <p>The Docker firewall integration is off.</p>
          {docker.backend?.strategy === "nftables" ? (
            docker.backend.published === "open" ? (
              status.active ? (
                <>
                  <p>Ports 80 and 443 will be open to everyone over IPv4.</p>
                  <p>Over IPv6 UFW closes them, unless a rule of its own allows them.</p>
                  {status.configured.ipv6 && <CommandBlock label="Open them over IPv6" text="sudo ufw allow proto tcp from ::/0 to any port 80,443" />}
                </>
              ) : (
                <p>Ports 80 and 443 will be open to everyone.</p>
              )
            ) : (
              <>
                <p>
                  {docker.backend.published === "some"
                    ? "Turn the integration on before you deploy: UFW opens 80 and 443 only where a rule says so."
                    : docker.backend.published === "unknown"
                      ? "Turn the integration on first: whether UFW opens ports 80 and 443 cannot be told."
                      : "Turn the integration on before you deploy: UFW closes ports 80 and 443 on this host."}
                </p>
                <Link to={`/hosts/${encodeURIComponent(hostId)}/firewall`} className="self-start underline underline-offset-4">
                  Open the firewall
                </Link>
              </>
            )
          ) : firewall ? (
            <>
              <p>The deploy allows ports 80 and 443 in the firewall as its last step.</p>
              <p>Then check them from outside and confirm that the instance is public.</p>
            </>
          ) : (
            <p>Open ports 80 and 443 to the internet yourself, then confirm that the instance is public.</p>
          )}
        </>
      )}
    </div>
  )
}

// whyNot says what the firewall of a host lacks for a deploy, which reads it first.
function whyNot(host: Host, state: ModuleState): string {
  if (!state.enabled) return `Its deploy reads the firewall first, and the Firewall module is off on ${host.name}.`
  if (isNotInstalled(state.reason)) return `It is deployed with UFW, which is not installed on ${host.name}.`
  return `Its deploy reads the firewall first, which is unavailable on ${host.name}: ${state.reason ?? "no reason was given"}.`
}

// NotDeployed is the page of a host without an instance.
function NotDeployed({ hostId, onDeploy }: { hostId: string; onDeploy: () => void }) {
  const admin = useCanOnHost("admin")
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const host = hosts.data?.hosts.find((h) => h.id === hostId)
  const firewall = host?.modules.find((m) => m.id === FIREWALL_MODULE)
  const without = firewall !== undefined && !(firewall.enabled && firewall.available) ? firewall : undefined
  let description = "It serves your domains over HTTPS with certificates of Let's Encrypt."
  let action: ReactNode = <Button onClick={onDeploy}>Deploy Nginx Proxy Manager</Button>
  if (host !== undefined && without !== undefined) {
    description = whyNot(host, without)
    action = without.enabled && isNotInstalled(without.reason) ? <InstallUfw host={host} /> : undefined
  }
  return <NotInstalled icon={Globe} name="Nginx Proxy Manager" description={description} action={admin ? action : undefined} />
}

// DeployDialog deploys NPM through npm.instance.deploy-public v2. The composite
// opens ports 80 and 443 for the NPM container when the host's Docker firewall
// integration is on, and otherwise as UFW rules when Darkpanel can manage the
// host's firewall, for IPv6 too when UFW's IPv6 setting is on. While Docker
// uses nftables, UFW's incoming rules decide over IPv6 alone, where docker-proxy
// serves a container of a network without it. So the form reads
// firewall.docker and firewall.status first and sends what it read.
function DeployDialog({ hostId, hidden, onCancel, onPlan }: { hostId: string; hidden: boolean; onCancel: () => void; onPlan: PlanChange }) {
  const base = useId()
  const [email, setEmail] = useState("")
  const docker = useQuery({
    queryKey: dockerQueryKey(hostId),
    queryFn: () => readResource<DockerStatus>(hostId, FIREWALL_MODULE, "docker"),
  })
  const status = useQuery({
    queryKey: statusQueryKey(hostId),
    queryFn: () => readResource<FirewallStatus>(hostId, FIREWALL_MODULE, "status"),
  })
  const integration = docker.isSuccess && docker.data.enabled && docker.data.supported
  const nftables = docker.data?.backend?.strategy === "nftables" && !integration
  const firewall = status.isSuccess && status.data.supported && !nftables
  const failures = new Set([docker, status].flatMap((read) => (read.isError ? [messageOf(read.error)] : [])))
  const missing = email.trim() === "" ? "Enter an email address" : failures.size > 0 ? "The firewall of this host has to be read first" : undefined

  function submit() {
    if (!docker.isSuccess || !status.isSuccess) return
    onPlan({
      scope: "controller",
      action: "npm.instance.deploy-public",
      version: NPM_DEPLOY_PUBLIC_VERSION,
      title: "Deploy Nginx Proxy Manager",
      input: { hostId, acmeEmail: email.trim(), integration, firewall, ipv6: status.data.configured.ipv6 },
    })
  }

  return (
    <FormDialog
      title="Deploy Nginx Proxy Manager"
      description="It runs in a container of its own and takes the ports 80 and 443."
      hidden={hidden}
      waiting={docker.isPending || status.isPending}
      missing={missing}
      onCancel={onCancel}
      onSubmit={submit}
    >
      <TextField id={`${base}-email`} label="Let's Encrypt email" value={email} note="The contact for certificates, and the name that the administrator signs in with." onChange={setEmail} />
      {(docker.isPending || status.isPending) && <Spinner aria-label="Loading the firewall state" />}
      {[...failures].map((failure) => (
        <Alert key={failure} variant="destructive" role="alert">
          <AlertDescription className="wrap-anywhere">{failure}</AlertDescription>
        </Alert>
      ))}
      {docker.isSuccess && status.isSuccess && <PortsNote hostId={hostId} integration={integration} firewall={firewall} docker={docker.data} status={status.data} />}
    </FormDialog>
  )
}

function InstanceCard({ status }: { status: InstanceStatus }) {
  const exposure = status.adminExposure
  const exposed = exposure !== null && exposure !== undefined
  return (
    <ResourceCard icon={Globe} title="Nginx Proxy Manager" status={status.running ? { status: "ok", label: "Running" } : { status: "error", label: "Stopped" }}>
      <div className="flex flex-wrap items-center gap-2">
        <StatusPill status={status.apiReady ? "ok" : "warn"} label={status.apiReady ? "API ready" : "API not ready"} />
        <StatusPill status={status.public === "confirmed" ? "ok" : "warn"} label={status.public === "confirmed" ? "Public confirmed" : "Public not confirmed"} />
        {exposed && <StatusPill status="warn" icon={ShieldAlert} label="Admin interface exposed" />}
        {status.upgradeAvailable && <StatusPill status="info" icon={CircleArrowUp} label="Upgrade available" />}
      </div>
      <div className="flex flex-wrap gap-1">
        <Fact label="Image" value={status.image} mono />
        <Fact label="Pinned image" value={status.pinnedImage} mono />
        <Fact label="Admin email" value={status.adminEmail} />
        <Fact label="Admin interface" value={exposed ? `https://${exposure.hostname}` : "not exposed"} />
      </div>
    </ResourceCard>
  )
}

function ExposeDialog({ hostId, hidden, onClose, onPlan }: { hostId: string; hidden: boolean; onClose: () => void; onPlan: PlanChange }) {
  const base = useId()
  const [hostname, setHostname] = useState("")
  const [accessList, setAccessList] = useState("")
  const ready = hostname.trim() !== "" && (accessList === "" || ACCESS_LIST_ID.test(accessList))

  function submit() {
    const host = hostname.trim().toLowerCase()
    onPlan({
      scope: "controller",
      action: "npm.admin.expose",
      title: `Expose the admin interface at ${host}`,
      input: { hostId, hostname: host, ...(accessList !== "" && { accessListId: Number(accessList) }) },
    })
  }

  return (
    <FormDialog
      title="Expose the admin interface"
      description="Publishes it over HTTPS on a hostname of yours. A warning stays on every page meanwhile."
      hidden={hidden}
      missing={hostname.trim() === "" ? "Enter a hostname" : ready ? undefined : "An access list ID is a number"}
      onCancel={onClose}
      onSubmit={submit}
    >
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${base}-hostname`}>Hostname</Label>
        <Input id={`${base}-hostname`} autoComplete="off" value={hostname} onChange={(e) => setHostname(e.target.value)} />
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${base}-access-list`}>Access list ID (optional)</Label>
        <Input id={`${base}-access-list`} inputMode="numeric" autoComplete="off" value={accessList} onChange={(e) => setAccessList(e.target.value)} />
      </div>
    </FormDialog>
  )
}

function RevealDialog({ credentials, onHide }: { credentials: AdminPassword; onHide: () => void }) {
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onHide())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>NPM admin credentials</DialogTitle>
          <DialogDescription>Shown once. Closing this dialog hides the password.</DialogDescription>
        </DialogHeader>
        <div className="flex flex-wrap gap-1">
          <Fact label="Email" value={credentials.email} />
          <Fact label="Password" value={credentials.password} mono secret />
        </div>
        <DialogFooter>
          <Button onClick={onHide}>Hide password</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// InstancePanel is the Instance tab of the NPM page: the instance's state and
// the changes it offers, or the deploy form while none is deployed. The
// admin password is fetched on demand and held only in component state, so
// it never enters the query cache.
export function InstancePanel({ hostId }: { hostId: string }) {
  const [pending, setPending] = useState<Pending>(null)
  const [dialog, setDialog] = useState<null | "deploy" | "expose" | "reveal">(null)
  const [revealed, setRevealed] = useState<AdminPassword | null>(null)
  const [revealError, setRevealError] = useState<string | null>(null)
  const [revealing, setRevealing] = useState(false)
  const query = useQuery({ queryKey: npmKey(hostId, "instance.status"), queryFn: () => readInstanceStatus(hostId) })

  function hide() {
    setRevealed(null)
    setDialog(null)
  }

  async function reveal() {
    setRevealing(true)
    setRevealError(null)
    try {
      const body = await request<{ value: unknown }>(
        "POST",
        "/api/v1/hosts/" + encodeURIComponent(hostId) + "/actions/npm.admin.reveal-password/v1/reveal",
        { input: {} },
      )
      if (!isAdminPassword(body.value)) throw new Error("The host answered with unexpected NPM admin credentials.")
      setRevealed({ email: body.value.email, password: body.value.password })
      setDialog("reveal")
    } catch (error) {
      setRevealError(messageOf(error))
    } finally {
      setRevealing(false)
    }
  }

  if (query.data === undefined) {
    if (query.isPending) return <Spinner aria-label="Loading the NPM instance" />
    return (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{messageOf(query.error)}</AlertDescription>
      </Alert>
    )
  }

  const status = query.data
  const exposure = status.adminExposure
  const host = (action: string, title: string) => setPending({ scope: "host", action, title, input: {} })

  return (
    <div className="flex flex-col gap-4">
      {status.deployed ? (
        <>
          <InstanceCard status={status} />
          {status.public !== "confirmed" && (
            <Alert variant="warning" role="status">
              <AlertDescription>Public access not confirmed. Confirm only once ports 80 and 443 reach this host.</AlertDescription>
            </Alert>
          )}
          <div className="flex flex-wrap items-center gap-2">
            <Can need="operate">{status.public !== "confirmed" && (
              <Button variant="outline" onClick={() => host("npm.instance.confirm-public", "Confirm that the instance is public")}>
                Confirm public
              </Button>
            )}
            <Button variant="outline" onClick={() => host("npm.instance.upgrade", "Upgrade Nginx Proxy Manager")}>
              Upgrade
            </Button>
            <Button variant="outline" onClick={() => host("npm.instance.remove", "Remove Nginx Proxy Manager")}>
              Remove instance
            </Button></Can>
            <Can need="admin"><BusyButton variant="outline" busy={revealing} onClick={() => void reveal()}>
              Reveal admin password
            </BusyButton>
            {exposure !== null && exposure !== undefined ? (
              <Button
                variant="outline"
                onClick={() =>
                  setPending({
                    scope: "controller",
                    action: "npm.admin.unexpose",
                    title: `Remove the admin exposure at ${exposure.hostname}`,
                    input: { hostId, hostname: exposure.hostname },
                  })
                }
              >
                Remove admin exposure
              </Button>
            ) : (
              <Button variant="outline" onClick={() => setDialog("expose")}>
                Expose admin interface
              </Button>
            )}</Can>
          </div>
          {revealError !== null && (
            <Alert variant="destructive" role="alert">
              <AlertDescription>{revealError}</AlertDescription>
            </Alert>
          )}
        </>
      ) : (
        <NotDeployed hostId={hostId} onDeploy={() => setDialog("deploy")} />
      )}
      {dialog === "deploy" && <DeployDialog hostId={hostId} hidden={pending !== null} onCancel={() => setDialog(null)} onPlan={setPending} />}
      {dialog === "expose" && <ExposeDialog hostId={hostId} hidden={pending !== null} onClose={() => setDialog(null)} onPlan={setPending} />}
      {dialog === "reveal" && revealed !== null && <RevealDialog credentials={revealed} onHide={hide} />}
      {/* Both change dialogs refetch ["resource", hostId] themselves on close; a second invalidation here would cancel that read and send another. */}
      {pending?.scope === "host" && (
        <NpmChange hostId={hostId} action={pending.action} title={pending.title} input={pending.input} onClose={() => setPending(null)} />
      )}
      {pending?.scope === "controller" && (
        <NpmControllerChange
          action={pending.action}
          version={pending.version}
          title={pending.title}
          input={pending.input}
          onBack={dialog === null ? undefined : () => setPending(null)}
          onClose={() => {
            setPending(null)
            setDialog(null)
          }}
        />
      )}
    </div>
  )
}
