import type { Status } from "@/components/visual/status"
import { asSentences, dropOlderKeyOf, enableOf, hostPath, publishOf, renewKeyOf, restartOf, serverPath, startOf, VOLUME, websocketsOf, type ServerReview } from "./headscale"
import type { Server, ServerStatus } from "./types"

// Seen is a server as a page knows it: what the controller last read of it, and, where its
// host was asked, what that says now.
export type Seen = Server & Partial<ServerStatus>

export interface Around {
  // Whether Docker answers on the server's host.
  docker: boolean
  // Whether a Cloudflare account is connected, whose DNS records Darkpanel can change.
  cloudflare: boolean
  // Whether somebody types another policy here, which starts from the one that is stored.
  typing?: boolean
}

// Offer is what can be done about a trouble: a change, a page to go to, or something that
// the page of the server opens. One with a reason cannot be taken now, and says why.
export type Offer = { label: string; reason?: string } & ({ review: ServerReview } | { to: string } | { open: "remove" | "add-line" | "relays" })

// Trouble is something about a server that is not as it should be.
export interface Trouble {
  id: string
  status: Status
  // What the pill says; without one the server's state is not affected.
  label?: string
  // The first sentence says it alone.
  lines: [string, ...string[]]
  // What the server or whoever answers at its name said.
  said?: string
  // What to do by hand, one after the other.
  steps?: string[]
  offers?: Offer[]
  // Whether its name can be checked again.
  check?: boolean
}

type TroubleOf = (server: Seen, around: Around) => Trouble | null

const BUSY = {
  backup: { label: "Stopped for a backup", line: "Stopped for a backup." },
  restore: { label: "Stopped for a restore", line: "Stopped for a restore." },
} as const

const dataGone = (server: Seen): Trouble => ({
  id: "data-gone",
  status: "error",
  label: "Data gone",
  lines: ["The data is gone.", "Every device must be signed in again, unless you restore a backup."],
  steps: [`Create the volume ${VOLUME} on the Docker tab.`, "Restore its snapshot in place on the Backups tab.", "Start the server here."],
  offers: [
    { label: `Docker of ${server.host}`, to: hostPath(server.hostId, "/docker") },
    { label: `Backups of ${server.host}`, to: hostPath(server.hostId, "/backups") },
    { label: "Start", review: startOf(server) },
    { label: "Remove", open: "remove" },
  ],
})

// What keeps a server from being asked. Nothing else is said of one then.
const standing: TroubleOf = (server, { docker }) => {
  const { hostId, host, lastError: said } = server
  const start: Offer = { label: "Start", review: startOf(server) }
  if (!server.online) return { id: "offline", status: "warn", label: "Host offline", lines: [`${host} is offline.`, "Devices that are signed in go on."] }
  if (server.off) {
    return {
      id: "off",
      status: "warn",
      label: "Turned off",
      lines: [`Headscale is turned off on ${host}.`, "The server runs on, but Darkpanel does not look after it."],
      offers: [{ label: "Enable", review: enableOf(server) }],
    }
  }
  if (!docker) return { id: "docker", status: "warn", label: "Docker does not answer", lines: ["Docker does not answer on this host."], offers: [{ label: `Docker of ${host}`, to: hostPath(hostId, "/docker") }] }
  if (server.phase === "creating") return { id: "creating", status: "info", label: "Being set up", lines: ["The server is being set up."], said }
  if (server.phase === "updating") return { id: "updating", status: "info", label: "Updating", lines: ["The server is being updated."], said }
  if (server.busy !== "") return { id: "busy", status: "info", label: BUSY[server.busy].label, lines: [BUSY[server.busy].line, "It starts again by itself."] }
  if (server.container === "missing") {
    return server.dataMissing === true ? dataGone(server) : { id: "gone", status: "error", label: "Container gone", lines: ["The container is gone.", ...(server.dataMissing === false ? ["The data is still there."] : [])], offers: [start] }
  }
  if (server.container === "stopped") return { id: "stopped", status: "error", label: "Stopped", lines: ["The server is stopped."], said, offers: [start] }
  if (server.container === "restarting") return { id: "restarting", status: "error", label: "Fails to start", lines: ["The server fails to start."], said, offers: [start] }
  if (!server.healthy) return { id: "silent", status: "error", label: "Does not answer", lines: ["The server runs, but does not answer on its host."], said, offers: [{ ...start, label: "Restart" }] }
  return null
}

// How the controller begins to say why it did not give a server another key, and why an older key
// is still there beside the new one; every other error of a server is why its host could not be read.
const RENEWAL = "the API key was not renewed: "
const OLDER = "an older API key could not be deleted: "

const after = (start: string) => ({ error }: Pick<Server, "error">) => (error.startsWith(start) ? asSentences(error.slice(start.length)) : undefined)

// notRenewed is why the key of a server was not renewed the last time, or nothing.
export const notRenewed = after(RENEWAL)

const olderLeft = after(OLDER)

// notRead is why the controller could not read a server the last time, or nothing.
export const notRead = (server: Pick<Server, "error">) => (server.error === "" || (notRenewed(server) ?? olderLeft(server)) !== undefined ? undefined : asSentences(server.error))

const refusedKey: TroubleOf = (server) =>
  server.key !== "refused"
    ? null
    : {
        id: "key",
        status: "error",
        label: "Key not accepted",
        lines: ["Reading the server failed: its key is not accepted.", "Darkpanel renews it by itself."],
        said: notRenewed(server),
        offers: [{ label: "Renew key", review: renewKeyOf(server) }],
      }

const oldKey: TroubleOf = (server) => {
  const said = notRenewed(server)
  return said === undefined || server.key === "refused" ? null : { id: "old-key", status: "warn", lines: ["The API key was not renewed."], said, offers: [{ label: "Renew key", review: renewKeyOf(server) }] }
}

const olderKey: TroubleOf = (server) => {
  const said = olderLeft(server)
  return said === undefined || server.key === "refused"
    ? null
    : { id: "older-key", status: "warn", lines: ["An older API key could not be deleted.", "Darkpanel tries again by itself."], said, offers: [{ label: "Delete it now", review: dropOlderKeyOf(server) }] }
}

const lastLook: TroubleOf = (server) => {
  const said = notRead(server)
  return said === undefined ? null : { id: "look", status: "warn", lines: ["The controller could not read this server the last time."], said, check: true }
}

// What a server that runs did not answer when its host asked it.
const unread: TroubleOf = ({ lastError = "" }) =>
  lastError === "" ? null : { id: "unread", status: "warn", lines: ["The server runs, but could not be read in full."], said: asSentences(lastError), check: true }

// The place on the page of a server behind a proxy of the admin's that says what this has
// to forward.
export const PROXY_SECTION = "your-proxy"

// What the public name leads to, seen from the controller.
const publicName: TroubleOf = (server, { cloudflare }) => {
  const { hostId, host, domain, proxy } = server
  const { state, detail } = server.public
  if (state === "ok") return null
  const npm = proxy === "npm"
  const trouble = (label: string, lines: Trouble["lines"], more: Partial<Trouble> = {}): Trouble => ({ id: "name", status: "error", label, lines, check: true, ...more })
  const toProxy: Offer[] = npm ? [] : [{ label: "What your proxy must forward", to: `${serverPath(hostId)}#${PROXY_SECTION}` }]
  // The states in which the name leads elsewhere, so that its record has to change.
  const records: Offer[] = cloudflare ? [{ label: "DNS records", to: "/cloudflare/dns" }] : []
  switch (state) {
    case "unknown":
      return trouble("Name not checked yet", [`Nobody has checked yet what ${domain} leads to.`], { status: "warn", said: asSentences(detail) })
    case "dns":
      return trouble("Name does not resolve", [`${domain} does not resolve.`, `Add a DNS record that points at ${host}.`], { offers: records })
    case "unreachable":
      return trouble("Nothing answers", [`Nothing answers at ${domain} on port 443.`], { said: asSentences(detail), offers: records })
    case "certificate": {
      const fault = detail.startsWith("the certificate ") ? `The certificate of ${domain} ${detail.slice("the certificate ".length)}.` : asSentences(detail)
      return trouble("Certificate not valid", [fault], { offers: npm ? [{ label: `Certificates of ${host}`, to: hostPath(hostId, "/npm") }] : [] })
    }
    case "upgrade":
      return npm
        ? trouble("WebSockets are off", ["WebSockets are off on its proxy host.", "No device can sign in."], { offers: [{ label: "Turn on WebSockets", review: websocketsOf(server) }] })
        : trouble("Upgrade header lost", ["Your proxy does not pass the Upgrade header.", "No device can sign in."], { offers: toProxy })
    case "proxy":
      return trouble("Proxy does not reach it", ["The proxy answers but does not reach Headscale."], { offers: toProxy })
    case "other":
      return detail.startsWith("another Headscale server")
        ? trouble("Another server answers", [`Another Headscale server answers at ${domain}.`, `Point its DNS record at ${host}.`], { offers: records })
        : trouble("Another program answers", [`Another program answers at ${domain}.`], { offers: records })
    case "cloudflare":
      return trouble("Behind Cloudflare", ["Cloudflare's proxy is in between.", "Set the DNS record to DNS only."], { offers: records })
    case "unpublished":
      return detail.startsWith("its proxy host is turned off")
        ? trouble("Proxy host turned off", ["Its proxy host is turned off in Nginx Proxy Manager.", "Turn it on there."], { offers: [{ label: `Nginx Proxy Manager of ${host}`, to: hostPath(hostId, "/npm") }] })
        : trouble("Not published", ["Not published: Nginx Proxy Manager has no proxy host for it."], { offers: [{ label: "Publish", review: publishOf(server) }] })
  }
}

// A restored backup brings the relays and settings of its time.
const otherConfig: TroubleOf = (server) =>
  server.otherConfig !== true
    ? null
    : {
        id: "config",
        status: "warn",
        lines: ["The server runs with other relays or settings than Darkpanel gave it, such as those of a restored backup.", "A restart puts that right."],
        offers: [{ label: "Restart", review: restartOf(server) }],
      }

const missingLine: TroubleOf = ({ cacheLine }, { typing = false }) =>
  cacheLine !== false
    ? null
    : {
        id: "line",
        status: "warn",
        lines: ["Devices that restart while this server is down lose their addresses."],
        offers: [{ label: "Add the line", open: "add-line", ...(typing && { reason: "Save or discard what you typed in the policy first." }) }],
      }

const changedRelays = ({ relayDrift, relaysFrom }: Seen): Trouble[] =>
  relayDrift.map(({ name, state }) => ({
    id: `relay-${name}`,
    status: "warn",
    lines: state === "changed" ? [`Relay ${name} changed.`, "Devices refuse it until the list is updated."] : [`Relay ${name} no longer exists.`, "Take it out of the list."],
    // The list can be changed once the server's host has said what is in it.
    offers: relaysFrom === undefined ? [] : [{ label: "Update the relay list", open: "relays" }],
  }))

// blockedBy is what keeps a server from being read and changed, or nothing.
export const blockedBy: TroubleOf = (server, around) => standing(server, around) ?? refusedKey(server, around)

// troublesOf is what is wrong with a server, the worst first. While its host or the server
// itself does not answer, nothing is said of its name or its lists, and where nobody can look
// that says why the last look failed.
export function troublesOf(server: Seen, around: Around): Trouble[] {
  const down = standing(server, around)
  if (down !== null) return frozen(server, around) ? [down] : [down, lastLook(server, around)].filter((t) => t !== null)
  return [refusedKey, publicName, oldKey, olderKey, lastLook, unread, otherConfig, missingLine].flatMap((of) => of(server, around) ?? []).concat(changedRelays(server))
}

export interface State {
  status: Status
  label: string
  // One sentence about it; empty when there is nothing to say.
  line: string
}

// stateOf is the state of a server in a word or two.
export function stateOf(server: Seen, around: Pick<Around, "docker">): State {
  const worst = troublesOf(server, { ...around, cloudflare: false }).find((t) => t.label !== undefined)
  return worst?.label === undefined ? { status: "ok", label: "Running", line: "" } : { status: worst.status, label: worst.label, line: worst.lines[0] }
}

// frozen tells whether nothing can be changed at a server now, whatever its own state is.
export const frozen = ({ online, off }: Seen, { docker }: Pick<Around, "docker">) => !online || off || !docker
