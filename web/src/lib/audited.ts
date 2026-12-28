import { useQuery } from "@tanstack/react-query"
import { readAction } from "@/api/client"
import type { AlertRuleList, AuditEntry, ChannelList } from "@/api/types"
import { listDestinations } from "@/lib/backup-destinations"
import type { Names } from "@/lib/use-names"
import type { MonitorList } from "@/modules/monitors/types"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"

// The members of an input that name what an action is about, the first of them
// that an input has. No other member is shown: only the CLI prints whole inputs.
// objectKeys of internal/core/lifecycle/object.go is the same list.
const OBJECT = ["username", "name", "container", "containerId", "project", "stack", "slug", "unit", "service", "hostname", "domain", "network", "database", "image", "destinationName", "repo", "jail", "package", "moduleId", "volume", "registry", "tunnel", "device", "node", "destination", "user", "object", "names", "domains", "path", "id"]
const MAX_LISTED = 3
const ID = /^[0-9A-HJKMNP-TV-Z]{26}$/
const CONTAINER_ID = /^[0-9a-f]{12}([0-9a-f]{52})?$/
const shortId = (id: string) => id.slice(0, 12)

// What an action knows by an id alone, and who lists it with its name. Only an admin
// is given such entries, and may read the lists.
const LISTS: Record<string, () => Promise<{ id: string; name: string }[]>> = {
  "backups.": () => listDestinations().then((r) => r.destinations),
  "metrics.alert.": () => readAction<AlertRuleList>("metrics.alert.list-rules", 1).then((r) => r.rules),
  "monitors.monitor.": () => readAction<MonitorList>("monitors.monitor.list", 1).then((r) => r.monitors),
  "notify.channel.": () => readAction<ChannelList>("notify.channel.list", 1).then((r) => r.channels),
}

// textOf is a value of an input as text: a list by its first members.
function textOf(value: unknown): string | undefined {
  if (typeof value === "number") return String(value)
  if (typeof value === "string") return value === "" ? undefined : value
  if (!Array.isArray(value)) return undefined
  const all = value.filter((v) => typeof v === "string")
  if (all.length === 0) return undefined
  const more = all.length - MAX_LISTED
  return all.slice(0, MAX_LISTED).join(", ") + (more > 0 ? ` and ${more} more` : "")
}

const inputOf = (e: AuditEntry) => (typeof e.input === "object" && e.input !== null ? (e.input as Record<string, unknown>) : {})

const ofChange = ({ identity }: Record<string, unknown>) => typeof identity === "string" && identity.startsWith("output of change ")

function rawObject(e: AuditEntry): string | undefined {
  const input = inputOf(e)
  const key = OBJECT.find((k) => textOf(input[k]) !== undefined)
  if (key !== undefined) return textOf(input[key])
  // What an answer that was shown is recorded as; that of a change is about that change.
  return ofChange(input) ? undefined : textOf(input.identity)
}

export interface About {
  object?: string
  // The id that object stands for.
  id?: string
  hosts?: string
}

// useAbout tells what each entry is about: its object by name, and the hosts that a
// controller's own action names in its input, since its entry has no host. A thing that
// is gone keeps the name that another entry has for it, such as that of its deletion. A
// container has the name of its own entry, since it can be renamed, with its short id
// behind it, since one made anew takes the same name.
export function useAbout(entries: AuditEntry[], names: Names): (e: AuditEntry) => About {
  const known = new Map<string, string>()
  const changes = new Map<string, string>()
  for (const e of entries) {
    const { id, name, hostId, destination, destinationName } = inputOf(e)
    const learn = (of: unknown, called: unknown) => {
      if (typeof of === "string" && ID.test(of) && typeof called === "string" && called !== "" && !ID.test(called) && !known.has(of)) known.set(of, called)
    }
    learn(id, name)
    learn(destination, destinationName)
    learn(id ?? (e.action.startsWith("core.host.") ? hostId : undefined), e.object)
    const raw = rawObject(e)
    if (raw !== undefined && CONTAINER_ID.test(raw) && typeof e.object === "string" && !known.has(raw)) known.set(raw, e.object)
    if (raw !== undefined && e.changeId !== null) changes.set(e.changeId, raw)
  }
  const nameless = (e: AuditEntry) => {
    const raw = rawObject(e)
    return raw !== undefined && ID.test(raw) && !known.has(raw)
  }
  const wanted = Object.keys(LISTS).filter((prefix) => entries.some((e) => e.action.startsWith(prefix) && nameless(e)))
  const admin = isAdmin(useSession().session)
  const lists = useQuery({
    queryKey: ["audit", "names", ...wanted],
    queryFn: async () => {
      const read = await Promise.allSettled(wanted.map((prefix) => LISTS[prefix]?.() ?? []))
      return new Map(read.flatMap((r) => (r.status === "fulfilled" ? r.value.map((o): [string, string] => [o.id, o.name]) : [])))
    },
    enabled: admin && wanted.length > 0,
    placeholderData: (previous) => previous,
  })
  const called = (action: string, raw: string, own: AuditEntry["object"]) => {
    if (CONTAINER_ID.test(raw)) {
      const name = own ?? known.get(raw)
      return name === undefined || name === raw ? shortId(raw) : `${name} (${shortId(raw)})`
    }
    if (!ID.test(raw)) return names.named(action, raw)
    return known.get(raw) ?? lists.data?.get(raw) ?? names.named(action, raw)
  }
  const hostName = (id: string) => {
    const name = names.host(id)
    return name === id ? (known.get(id) ?? id) : name
  }
  return (e) => {
    const input = inputOf(e)
    const hosts = [input.hostId, input.hosts, input.hostIds].flat().filter((id) => typeof id === "string" && id !== "")
    const raw = rawObject(e) ?? (e.changeId === null ? undefined : changes.get(e.changeId))
    const object = raw === undefined ? undefined : called(e.action, raw, e.object)
    return { object, id: object === raw ? undefined : raw, hosts: textOf(hosts.map((id) => hostName(id as string))) }
  }
}

export const FILTERS = ["host", "user", "action"] as const
// "" for each that is not set.
export type AuditFilter = Record<(typeof FILTERS)[number], string>

// What the log records besides the actions that have a title.
export const EVENT_TITLES: Partial<Record<string, string>> = {
  "agent.policy.reload": "Reload the policy of an agent",
  "backups.destination.probe": "Reach a backup destination",
  "backups.repo.secret": "Read the password of a backup repository",
  "cloudflare.tunnel.token": "Read the token of a Cloudflare tunnel",
  "console.terminal.close": "Close a terminal",
  "core.auth.login": "Sign in",
  "core.auth.logout": "Sign out",
  "core.auth.tailnet-changed": "Notice another tailnet",
  "core.host.enroll-local": "Enroll the controller's own host",
  "core.journal.put-back": "Notice a host put back to an older image",
  "core.uninstall": "Uninstall Darkpanel from a host",
  "core.user.activate": "Activate a user",
  "core.user.create": "Create a user",
  "core.user.delete": "Delete a user",
  "core.user.reset-password": "Reset the password of a user",
  "core.user.reset-totp": "Reset the authenticator of a user",
  "monitors.check.run": "Run the check of a monitor",
  "monitors.check.try": "Try a check of a monitor",
  "notify.channel.test": "Test a notification channel",
  "panel.listener.revoke": "Take a public address off the panel",
}

export const eventTitle = (action: string, titleOf: (action: string) => string) => EVENT_TITLES[action] ?? titleOf(action)

const PHASES: Partial<Record<string, string>> = {
  apply: "",
  check: "",
  delete: "",
  login: "",
  logout: "",
  open: "",
  close: "",
  confirm: "Confirmed",
  revert: "Taken back",
  "revert-watchdog": "Taken back, nobody confirmed",
  recover: "Settled after an interruption",
  interrupt: "Interrupted",
  undo: "Undone",
  resolve: "Effect resolved",
  release: "Lock released",
  reveal: "",
  "uninstall-abort": "Given up",
  intent: "Started",
  result: "Ended",
}

// phaseText is which part of an action an entry is of, or "" for the action as a whole.
export const phaseText = (e: AuditEntry) => (e.phase === "reveal" && ofChange(inputOf(e)) ? "Secret shown" : (PHASES[e.phase] ?? e.phase))
