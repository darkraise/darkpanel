import { useEffect, useRef, useState } from "react"
import { useMutation } from "@tanstack/react-query"
import { ArrowLeft, Router } from "lucide-react"
import { Link, NavLink, useLocation, useNavigate, useParams } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { toast } from "darkraise-ui/components/sonner"
import { errorMessage } from "@/api/client"
import type { Host } from "@/api/types"
import { PageNotFound } from "@/components/page-not-found"
import { ReadState } from "@/components/section"
import { CopyField } from "@/components/secret-clipboard"
import { Fact } from "@/components/visual/fact"
import { SectionHeader } from "@/components/visual/section-header"
import { formatDay } from "@/lib/format"
import { usePageTitle } from "@/lib/page-title"
import { useDraft } from "@/lib/policy-draft"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { AddDevice } from "./add-device"
import { AddHost } from "./add-host"
import { DevicesPage } from "./devices-page"
import {
  addLineOf, CONTAINER, devicesText, dockerAnswers, guideAt, hostPath, isAddress, moduleOf, PORT, publishOf, readPolicy, renewKeyOf, restartOf, serverPath, unpublishOf, updateOf, useCheck, useCloudflare, useHosts, useServerReviews, useServers, useStatus, VOLUME, type ServerReview,
} from "./headscale"
import { KeysPage } from "./keys-page"
import { inNetwork } from "./manage"
import { AsOf, DialogMenu, News, ReviewServer, Troubles, Warning, type Opened } from "./parts"
import { PolicyPage } from "./policy-page"
import { Unpublishing } from "./reach"
import { RelaysDialog } from "./relays-dialog"
import { RemoveDialog } from "./remove-dialog"
import { blockedBy, frozen, notRead, notRenewed, PROXY_SECTION, stateOf, troublesOf, type Seen } from "./states"
import type { Facts, Registered, Server, ServerStatus } from "./types"
import { UsersPage } from "./users-page"

// Known is what only the controller can say of a server, beside its host.
type Known = Omit<Server, keyof Facts | "hostId" | "host" | "online">

// What it does not know yet of a server that was just deployed.
const UNREAD: Known = {
  off: false, recorded: false, updateAvailable: "", keptDomain: "", relayDrift: [], public: { state: "unknown", detail: "", checkedAt: null }, checkedAt: null, error: "",
}

function knownOf({ off, recorded, updateAvailable, keptDomain, relayDrift, public: name, checkedAt, error }: Known): Known {
  return { off, recorded, updateAvailable, keptDomain, relayDrift, public: name, checkedAt, error }
}

// seenOf is the server of a host, or undefined without one. What the host says of its server
// now goes before what the controller read of it last. What the controller knows itself goes
// before both: a host that was broken into may name another one, which the changes of this page
// would go to then.
function seenOf(host: Host | undefined, row: Server | undefined, now: ServerStatus | undefined): Seen | undefined {
  if (host !== undefined && now !== undefined) return now.deployed ? { ...now, ...knownOf(row ?? UNREAD), hostId: host.id, host: host.name, online: host.online } : undefined
  return row?.deployed === true ? { ...row, online: host?.online ?? row.online } : undefined
}

function relaysText({ relays, relaysFrom }: Seen): string {
  const names = [...(relaysFrom === undefined || relaysFrom === null ? [] : ["Tailscale's"]), ...relays.map((r) => r.name)]
  return names.length === 0 ? "—" : names.join(", ")
}

function ServerFacts({ server }: { server: Seen }) {
  const { hostId, host, url, version, updateAvailable, baseDomain, proxy, keyExpires } = server
  const until = keyExpires === null ? "—" : `until ${formatDay(keyExpires, true)}`
  return (
    <div role="group" aria-label="About the server" className="flex flex-wrap items-center gap-2">
      <Fact label="Address" value={url} mono />
      <Fact label="Host" value={host} to={hostPath(hostId)} />
      <Fact label="Version" value={version === "" ? "—" : updateAvailable === "" ? version : `${version}, ${updateAvailable} available`} mono />
      <Fact label="Devices" value={devicesText(server)} />
      <Fact label="Names end in" value={baseDomain} mono />
      <Fact label="Published through" value={proxy === "npm" ? "Nginx Proxy Manager" : "Your own proxy"} />
      <Fact label="Relays" value={relaysText(server)} />
      <Fact label="API key, renewed by itself" value={notRenewed(server) === undefined ? until : `${until}, not renewed`} />
    </div>
  )
}

const ADDRESS = /^\d{1,3}(\.\d{1,3}){3}$/

// ProxyValues are what goes into the settings of a proxy. Its host sends two of them, so they
// are shown only when they are what they should be.
function ProxyValues({ server: { host, url, address } }: { server: Seen }) {
  if (!isAddress(url) || !ADDRESS.test(address)) return <Warning lines={[`${host} reports no valid address of this server.`, "It is not shown, because it would go into the settings of your proxy."]} />
  const target = `http://${address}:${PORT}`
  return (
    <>
      <ul className="flex min-w-0 list-disc flex-col gap-1 ps-5 text-sm">
        <li className="wrap-anywhere">{`Forward ${url} to ${target} over HTTP/1.1.`}</li>
        <li>Pass the Upgrade and Connection headers, also of POST requests.</li>
        <li className="wrap-anywhere">{`In a container, join it to the external network ${CONTAINER}.`}</li>
      </ul>
      <div className="grid min-w-0 grid-cols-1 gap-3 md:grid-cols-3">
        <CopyField id="hs-proxy-from" label="Server address" value={url} />
        <CopyField id="hs-proxy-to" label="Forward to" value={target} />
        <CopyField id="hs-proxy-network" label="Docker network" value={CONTAINER} />
      </div>
    </>
  )
}

// YourProxy says what a proxy of the admin's has to do.
function YourProxy({ server, disabled, onPublish }: { server: Seen; disabled: boolean; onPublish: () => void }) {
  const { hash, key } = useLocation()
  const heading = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (hash === `#${PROXY_SECTION}`) heading.current?.focus()
  }, [hash, key])
  return (
    <section aria-label="Your proxy" className="flex min-w-0 flex-col gap-3">
      <div ref={heading} id={PROXY_SECTION} tabIndex={-1} className="outline-none">
        <SectionHeader title="Your proxy" />
      </div>
      <ProxyValues server={server} />
      <div className="flex flex-wrap items-center gap-3">
        <a href={guideAt("a-proxy-of-your-own")} target="_blank" rel="noreferrer" className="text-sm underline underline-offset-4">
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

// The pages of a server, by the end of their address.
const PAGES = { "": "Overview", "/devices": "Devices", "/users": "Users", "/keys": "Keys", "/policy": "Policy" } as const
type Page = keyof typeof PAGES
const LISTS = { "/devices": DevicesPage, "/users": UsersPage, "/keys": KeysPage, "/policy": PolicyPage }

function Pages({ hostId }: { hostId: string }) {
  return (
    <nav aria-label="Pages of the server" className="flex flex-wrap gap-4">
      {Object.entries(PAGES).map(([page, label]) => (
        <NavLink key={page} to={serverPath(hostId, page)} end className={({ isActive }) => (isActive ? "font-medium underline underline-offset-4" : "text-muted-foreground underline-offset-4 hover:underline")}>
          {label}
        </NavLink>
      ))}
    </nav>
  )
}

const notOurs = ({ proxy }: Seen) => [
  "This controller neither deployed nor published this server, so it adds no host to it.",
  proxy === "own" ? "Publish it through Nginx Proxy Manager, or remove it and deploy it again on its data." : "Remove it, and deploy it again on its data.",
]

// What is open on the page: a dialog that adds a host or another device, the one with the
// relays, or the one that removes the server, as the second step when it was published before.
type Open = { kind: "join" | "device" } | { kind: "relays"; outdated: boolean } | { kind: "remove"; second: boolean }

interface RunningServerProps {
  server: Seen
  // Whether this controller deployed or published it; not known while the controller has not
  // read it.
  ours: boolean | undefined
  docker: boolean
  page: Page
}

function RunningServer({ server, ours, docker, page }: RunningServerProps) {
  usePageTitle(page === "" ? `${server.domain} · Headscale` : `${PAGES[page]} · ${server.domain}`)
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
  const [draft, setDraft] = useDraft(server.hostId)

  const around = { docker, cloudflare, typing: draft !== null }
  const state = stateOf(server, around)
  const still = frozen(server, around)
  const blocked = blockedBy(server, around)
  // A list says only why it cannot be read, and the policy what it lacks.
  const troubles = troublesOf(server, around).filter(({ id }) => page === "" || id === blocked?.id || (page === "/policy" && id === "line"))
  // The other pages say themselves what takes the focus when a change took away what had it.
  const fallback = (page === "" || page === "/devices") && { [FALLBACK_FOCUS]: "" }

  function remove() {
    if (server.proxy !== "npm") setOpen({ kind: "remove", second: false })
    else reviews.open({ ...unpublishOf(server), note: <Unpublishing hostId={server.hostId} />, next: () => setOpen({ kind: "remove", second: true }) })
  }
  function look() {
    const failed = (description: string) => toast.error("The server could not be read", { description })
    check.mutate(server.hostId, {
      onSuccess: (read) => {
        const why = notRead(read)
        if (why !== undefined) failed(why)
      },
      onError: (err) => failed(errorMessage(err)),
    })
  }
  function show(what: Opened) {
    if (what === "remove") remove()
    else if (what === "relays") setOpen({ kind: "relays", outdated: true })
    else addLine.mutate()
  }
  const List = page === "" ? null : LISTS[page]
  const items: [string, () => void][] = [["Restart", () => reviews.open(restartOf(server))]]
  if (blocked === null) {
    if (server.updateAvailable !== "") items.push([`Update to ${server.updateAvailable}`, () => reviews.open(updateOf(server))])
    // The list can be changed once the server's host has said what is in it.
    if (server.relaysFrom !== undefined) items.push(["Relays", () => setOpen({ kind: "relays", outdated: false })])
    items.push(["Renew key", () => reviews.open(renewKeyOf(server, true))])
  }
  items.push(["Remove", remove])

  return (
    <>
      <SectionHeader
        level={1}
        icon={Router}
        title={server.domain}
        status={state}
        actions={
          <>
            {/* The controller sends no host to a name that only another host tells. */}
            {ours === true && (
              <Button variant="outline" disabled={blocked !== null} {...fallback} onClick={() => setOpen({ kind: "join" })}>
                Add host
              </Button>
            )}
            <Button variant="outline" disabled={blocked !== null} {...(ours !== true && fallback)} onClick={() => setOpen({ kind: "device" })}>
              Add device
            </Button>
            <DialogMenu of={server.domain} disabled={still} items={items} />
          </>
        }
      />
      <News lines={[`${server.domain}: ${state.label}. ${state.line}`]} />
      <Pages hostId={server.hostId} />
      {page === "" && still && server.checkedAt !== null && <AsOf at={server.checkedAt} />}
      {page === "" && ours === false && <Warning label="Not deployed by this controller" lines={notOurs(server)} />}
      <Troubles
        troubles={troubles}
        checking={check.isPending}
        opening={addLine.isPending ? "add-line" : undefined}
        onReview={reviews.open}
        onOpen={show}
        onCheck={look}
      />
      {List !== null ? (
        <List server={server} live={blocked === null} />
      ) : (
        <>
          <ServerFacts server={server} />
          {server.proxy === "own" && <YourProxy server={server} disabled={still} onPublish={() => reviews.open(publishOf(server))} />}
          <Backup server={server} />
        </>
      )}
      <AddHost open={open?.kind === "join"} servers={[server]} onClose={close} />
      {open?.kind === "device" && (
        <AddDevice
          server={server}
          hidden={reviews.review !== null}
          onCancel={close}
          onReview={(review) =>
            reviews.open({
              ...review,
              next: ({ output }) => {
                close()
                toast.success(inNetwork(output as Registered | null))
              },
            })
          }
        />
      )}
      {open?.kind === "relays" && <RelaysDialog server={server} outdated={open.outdated} hidden={reviews.review !== null} onCancel={close} onReview={reviews.open} />}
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
                setDraft(null)
                toast.success(review.done)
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

function HostServer({ hostId, page }: { hostId: string; page: Page }) {
  const hosts = useHosts()
  const list = useServers()
  const host = hosts.data?.hosts.find((h) => h.id === hostId)
  const row = list.data?.servers.find((s) => s.hostId === hostId)
  const docker = dockerAnswers(host)
  // A host that is offline, or where the module is off or cannot be used, answers nothing.
  const asked = host?.online === true && moduleOf(host)?.enabled === true && docker
  const status = useStatus(hostId, asked)
  const server = seenOf(host, row, asked ? status.data : undefined)
  // What is still to come, or did not, before it is known that there is no server. What was
  // read before the page opened may be from before the server was deployed.
  const open = [hosts, list, ...(asked ? [status] : [])].find((read) => read.isPending || read.isError || !read.isFetchedAfterMount)
  return (
    <div className="flex flex-col gap-4">
      <AllServers />
      {server !== undefined ? (
        <>
          {asked && status.isError && <ReadState what="what the server says now" read={status} />}
          <RunningServer server={server} ours={row?.recorded} docker={docker} page={page} />
        </>
      ) : open !== undefined ? (
        <ReadState what="the server" read={{ ...open, isPending: true }} />
      ) : (
        <NoServer host={host?.name ?? hostId} />
      )}
    </div>
  )
}

// What is open on the page of one server does not carry over to that of another.
export function ServerPage() {
  const { hostId = "", page } = useParams()
  const at = page === undefined ? "" : `/${page}`
  return at in PAGES ? <HostServer key={hostId} hostId={hostId} page={at as Page} /> : <PageNotFound />
}
