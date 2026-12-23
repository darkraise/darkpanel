import { useEffect, useRef, useState } from "react"
import { useMutation } from "@tanstack/react-query"
import { ArrowLeft, Router } from "lucide-react"
import { Link, useLocation, useNavigate, useParams } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { toast } from "darkraise-ui/components/sonner"
import { errorMessage } from "@/api/client"
import type { Host } from "@/api/types"
import { ReadState } from "@/components/section"
import { CopyField } from "@/components/secret-clipboard"
import { Fact } from "@/components/visual/fact"
import { SectionHeader } from "@/components/visual/section-header"
import { formatDay } from "@/lib/format"
import { usePageTitle } from "@/lib/page-title"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { AddHost } from "./add-host"
import {
  addLineOf, CONTAINER, devicesText, dockerAnswers, GUIDE, hostPath, moduleOf, PORT, publishOf, readPolicy, restartOf, unpublishOf, useCheck, useCloudflare, useHosts, useServerReviews, useServers, useStatus, VOLUME, when, type ServerReview,
} from "./headscale"
import { News, ReviewServer, ServerMenu, Troubles, type Opened } from "./parts"
import { RemoveDialog } from "./remove-dialog"
import { frozen, PROXY_SECTION, stateOf, troublesOf, type Seen } from "./states"
import type { Facts, Server, ServerStatus } from "./types"

// What the controller does not know yet of a server that was just deployed.
const UNREAD: Omit<Server, keyof Facts | "hostId" | "host" | "online"> = {
  off: false, recorded: false, updateAvailable: "", keptDomain: "", relayDrift: [], public: { state: "unknown", detail: "", checkedAt: null }, checkedAt: null, error: "",
}

// seenOf is the server of a host, or undefined without one. What the host says now goes
// before what the controller read of it last.
function seenOf(host: Host | undefined, row: Server | undefined, now: ServerStatus | undefined): Seen | undefined {
  if (host !== undefined && now !== undefined) return now.deployed ? { ...UNREAD, hostId: host.id, host: host.name, ...row, ...now, online: host.online } : undefined
  return row?.deployed === true ? { ...row, online: host?.online ?? row.online } : undefined
}

function relaysText({ relays, relaysFrom }: Seen): string {
  const names = [...(relaysFrom === undefined || relaysFrom === null ? [] : ["Tailscale's"]), ...relays.map((r) => r.name)]
  return names.length === 0 ? "—" : names.join(", ")
}

function ServerFacts({ server }: { server: Seen }) {
  const { hostId, host, url, version, updateAvailable, baseDomain, proxy, keyExpires } = server
  return (
    <div role="group" aria-label="About the server" className="flex flex-wrap items-center gap-2">
      <Fact label="Address" value={url} mono />
      <Fact label="Host" value={host} to={hostPath(hostId)} />
      <Fact label="Version" value={version === "" ? "—" : updateAvailable === "" ? version : `${version}, ${updateAvailable} available`} mono />
      <Fact label="Devices" value={devicesText(server)} />
      <Fact label="Names end in" value={baseDomain} mono />
      <Fact label="Published through" value={proxy === "npm" ? "Nginx Proxy Manager" : "Your own proxy"} />
      <Fact label="Relays" value={relaysText(server)} />
      <Fact label="API key, renewed by itself" value={keyExpires === null ? "—" : `until ${formatDay(keyExpires, true)}`} />
    </div>
  )
}

// YourProxy says what a proxy of the admin's has to do.
function YourProxy({ server, disabled, onPublish }: { server: Seen; disabled: boolean; onPublish: () => void }) {
  const { hash, key } = useLocation()
  const heading = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (hash === `#${PROXY_SECTION}`) heading.current?.focus()
  }, [hash, key])
  const target = `http://${server.address}:${PORT}`
  return (
    <section aria-label="Your proxy" className="flex min-w-0 flex-col gap-3">
      <div ref={heading} id={PROXY_SECTION} tabIndex={-1} className="outline-none">
        <SectionHeader title="Your proxy" />
      </div>
      <ul className="flex min-w-0 list-disc flex-col gap-1 ps-5 text-sm">
        <li className="wrap-anywhere">{`Forward ${server.url} to ${target} over HTTP/1.1.`}</li>
        <li>Pass the Upgrade and Connection headers, also of POST requests.</li>
        <li className="wrap-anywhere">{`In a container, join it to the external network ${CONTAINER}.`}</li>
      </ul>
      <div className="grid min-w-0 grid-cols-1 gap-3 md:grid-cols-3">
        <CopyField id="hs-proxy-from" label="Server address" value={server.url} />
        <CopyField id="hs-proxy-to" label="Forward to" value={target} />
        <CopyField id="hs-proxy-network" label="Docker network" value={CONTAINER} />
      </div>
      <div className="flex flex-wrap items-center gap-3">
        <a href={`${GUIDE}#before-you-start`} target="_blank" rel="noreferrer" className="text-sm underline underline-offset-4">
          Examples for nginx and Caddy
        </a>
        <Button size="sm" variant="outline" disabled={disabled} onClick={onPublish}>
          Publish through Nginx Proxy Manager
        </Button>
      </div>
    </section>
  )
}

function Backup({ server: { hostId, host } }: { server: Seen }) {
  return (
    <section aria-label="Backup" className="flex flex-col gap-2">
      <SectionHeader title="Backup" />
      <p className="text-sm wrap-anywhere">{`Back up the volume ${VOLUME} with its container stopped.`}</p>
      <Link to={hostPath(hostId, "/backups")} className="self-start text-sm wrap-anywhere underline underline-offset-4">
        {`Backups of ${host}`}
      </Link>
    </section>
  )
}

function AllServers() {
  return (
    <Link to="/headscale" className="inline-flex items-center gap-1 self-start text-sm underline-offset-4 hover:underline">
      <ArrowLeft aria-hidden className="size-4" />
      All servers
    </Link>
  )
}

function NoServer({ host }: { host: string }) {
  return (
    <div className="dr-empty-state">
      <h1 className="dr-empty-state-title wrap-anywhere">{`${host} runs no Headscale server.`}</h1>
    </div>
  )
}

// What is open on the page: the dialog that adds a host, or the one that removes the
// server, as the second step when it was published before.
type Open = { kind: "join" } | { kind: "remove"; second: boolean }

function RunningServer({ server, docker }: { server: Seen; docker: boolean }) {
  usePageTitle(`${server.domain} · Headscale`)
  const navigate = useNavigate()
  const cloudflare = useCloudflare()
  const check = useCheck()
  const [open, setOpen] = useState<Open | null>(null)
  const close = () => setOpen(null)
  const reviews = useServerReviews(close)
  useFocusFallback(open !== null || reviews.review !== null)
  const addLine = useMutation({
    // The change names the policy that it starts from.
    mutationFn: () => readPolicy(server.hostId),
    onSuccess: ({ hash }) => reviews.open(addLineOf(server, hash)),
    onError: (err) => toast.error("Couldn't read the policy", { description: errorMessage(err) }),
  })

  const around = { docker, cloudflare }
  const state = stateOf(server, around)
  const still = frozen(server, around)

  function remove() {
    if (server.proxy !== "npm") setOpen({ kind: "remove", second: false })
    else reviews.open({ ...unpublishOf(server), note: "Step 1 of 2. No device reaches the server from then on.", next: () => setOpen({ kind: "remove", second: true }) })
  }
  function show(what: Opened) {
    if (what === "remove") remove()
    else addLine.mutate()
  }

  return (
    <>
      <SectionHeader
        level={1}
        icon={Router}
        title={server.domain}
        status={state}
        actions={
          <>
            <Button variant="outline" disabled={still || !server.healthy} {...{ [FALLBACK_FOCUS]: "" }} onClick={() => setOpen({ kind: "join" })}>
              Add host
            </Button>
            <ServerMenu
              of={server.domain}
              disabled={still}
              items={[
                ["Restart", () => reviews.open(restartOf(server))],
                ["Remove", remove],
              ]}
            />
          </>
        }
      />
      <News lines={[`${server.domain}: ${state.label}. ${state.line}`]} />
      {still && server.checkedAt !== null && <p className="text-sm text-muted-foreground">{`As of ${when(server.checkedAt)}`}</p>}
      <Troubles
        troubles={troublesOf(server, around)}
        checking={check.isPending}
        opening={addLine.isPending ? "add-line" : undefined}
        onReview={reviews.open}
        onOpen={show}
        onCheck={() => check.mutate(server.hostId, { onError: (err) => toast.error("Couldn't check the server", { description: errorMessage(err) }) })}
      />
      <ServerFacts server={server} />
      {server.proxy === "own" && <YourProxy server={server} disabled={still} onPublish={() => reviews.open(publishOf(server))} />}
      <Backup server={server} />
      <AddHost open={open?.kind === "join"} servers={[server]} onClose={close} />
      {open?.kind === "remove" && (
        <RemoveDialog
          server={server}
          second={open.second}
          hidden={reviews.review !== null}
          onCancel={close}
          onReview={(review: ServerReview) =>
            reviews.open({
              ...review,
              next: () => {
                toast(review.done)
                void navigate("/headscale")
              },
            })
          }
        />
      )}
      <ReviewServer reviews={reviews} />
    </>
  )
}

function HostServer({ hostId }: { hostId: string }) {
  const hosts = useHosts()
  const list = useServers()
  const host = hosts.data?.hosts.find((h) => h.id === hostId)
  const row = list.data?.servers.find((s) => s.hostId === hostId)
  const docker = dockerAnswers(host)
  // A host that is offline, or where the module is off or cannot be used, answers nothing.
  const asked = host?.online === true && moduleOf(host)?.enabled === true && docker
  const status = useStatus(hostId, asked)
  const server = seenOf(host, row, asked ? status.data : undefined)
  // What is still to come, or did not, before it is known that there is no server.
  const open = [hosts, list, ...(asked ? [status] : [])].find((read) => read.isPending || read.isError)
  return (
    <div className="flex flex-col gap-4">
      <AllServers />
      {server !== undefined ? (
        <>
          {asked && status.isError && <ReadState what="what the server says now" read={status} />}
          <RunningServer server={server} docker={docker} />
        </>
      ) : open !== undefined ? (
        <ReadState what="the server" read={open} />
      ) : (
        <NoServer host={host?.name ?? hostId} />
      )}
    </div>
  )
}

// What is open on the page of one server does not carry over to that of another.
export function ServerPage() {
  const { hostId = "" } = useParams()
  return <HostServer key={hostId} hostId={hostId} />
}
