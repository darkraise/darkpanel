import { formatAgo, formatDay } from "@/lib/format"
import type { DerpServerView } from "@/modules/derp/types"
import { isAddress, RESTARTS, type ServerReview } from "./headscale"
import type { State } from "./states"
import type { Device, HostOption, HostOptions, JoinKey, Registered, Relay, RelayChoice, Server, User } from "./types"

// The words of a server's devices, users, keys and relays, and the changes of them.

type Pill = Pick<State, "status" | "label">
type On = Pick<Server, "hostId">

const change = ({ hostId }: On, action: string, title: string, input: Record<string, unknown>, done: string): ServerReview => ({ hostId, agent: true, action, title, input, done })

// ownerText is who a device or a key belongs to: its tags, or else a user.
export const ownerText = ({ user, tags }: Pick<Device, "user" | "tags">) => (tags.length === 0 ? user : tags.join(", "))

const passed = (iso: string) => Date.parse(iso) <= Date.now()

// ---- Devices

export const signedOut = ({ expires }: Device) => expires !== null && passed(expires)

export function devicePill(device: Device): Pill {
  if (signedOut(device)) return { status: "off", label: "Signed out" }
  if (device.online) return { status: "ok", label: "Online" }
  return { status: "off", label: device.lastSeen === null ? "Offline" : `Offline, seen ${formatAgo(device.lastSeen).toLowerCase()}` }
}

export const expiryText = ({ expires }: Device) => (expires === null ? "Never" : formatDay(expires, true))

// Way is something that a device offers others a way to.
export interface Way {
  route: string
  label: string
  approved: boolean
  serving: boolean
}

// The server takes the internet over IPv6 with it.
const INTERNET = "0.0.0.0/0"

export const waysOf = ({ routes, exitNode }: Device): Way[] => [
  ...routes.map(({ prefix, ...of }) => ({ route: prefix, label: prefix, ...of })),
  ...(exitNode.offered || exitNode.approved ? [{ route: INTERNET, label: "Exit node, all internet traffic", approved: exitNode.approved, serving: false }] : []),
]

export function routesText(device: Device): string {
  const ways = waysOf(device)
  return ways.length === 0 ? "—" : `${ways.filter((w) => w.approved).length} of ${ways.length} approved`
}

const DEVICE_NAME = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/

export function deviceNameProblem(name: string, { name: now }: Device): string | undefined {
  if (name === now) return "It has this name already."
  return DEVICE_NAME.test(name) ? undefined : "Use up to 63 lower-case letters, digits and hyphens, with no hyphen at either end."
}

export const renameOf = (on: On, { id, name }: Device, to: string) => change(on, "headscale.node.rename", `Rename ${name} to ${to}`, { node: id, name: to }, `${name} is called ${to} now`)

export const tagsOf = (on: On, { id, name }: Device, tags: string[]) => change(on, "headscale.node.set-tags", `Change the tags of ${name}`, { node: id, tags }, `The tags of ${name} are changed`)

export const routesOf = (on: On, { id, name }: Device, routes: string[]) => change(on, "headscale.node.set-routes", `Change the routes of ${name}`, { node: id, routes }, `The routes of ${name} are changed`)

export const expiryOf = (on: On, { id, name }: Device, expires: string | null) =>
  change(on, "headscale.node.set-expiry", `Change the expiry of ${name}`, { node: id, expires }, expires === null ? `${name} never expires` : `${name} expires on ${formatDay(expires, true)}`)

export const signOutOf = (on: On, { id, name }: Device) => change(on, "headscale.node.expire", `Sign out ${name}`, { node: id }, `${name} is signed out`)

export const deleteOf = (on: On, { id, name }: Device) => change(on, "headscale.node.delete", `Delete ${name}`, { node: id }, `${name} is deleted`)

// inNetwork is said of a device that was let in.
export const inNetwork = (device: Registered | null) => (device === null ? "The device is in the network" : `${device.name} is in the network${device.again ? " again" : ""}`)

// ---- The hosts that Darkpanel reaches through the network

const listed = (names: string[]) => [names.slice(0, -1).join(", "), names[names.length - 1]].filter((part) => part !== "").join(" and ")

// linked are the names of the hosts that the controller last reached through the network of a
// server.
const linked = (hosts: HostOption[]) => hosts.filter((h) => h.notes.includes("agentOverTailnet")).map((h) => h.name)

// What stands for an answer that did not come.
const NO_ANSWER: HostOptions = { hosts: [], unread: "the hosts could not be asked" }

const reached = (names: string[]) => `Darkpanel last reached ${listed(names)} through this network.`
const offline = (names: string[], when: string) => `If it still does, ${names.length === 1 ? `${names[0]} goes` : "they go"} offline here ${when}.`
const WHICH = "Could not tell which hosts Darkpanel reaches through this network."
const MORE = "There may be more: the server's devices could not be listed."

// policyReach says which hosts a policy may cut off for good, or nothing.
export function policyReach({ hosts, unread }: HostOptions = NO_ANSWER): string | undefined {
  const names = linked(hosts)
  if (names.length === 0) return unread === "" ? undefined : WHICH
  const undone = `${reached(names)} A policy that blocks ${names.length === 1 ? "it can only be undone on that host" : "them can only be undone on those hosts"}.`
  return unread === "" ? undone : `${undone} ${MORE}`
}

// serverReach says which hosts Darkpanel may lose with a server, a sentence in each line.
export function serverReach({ hosts, unread }: HostOptions = NO_ANSWER): string[] {
  const names = linked(hosts)
  if (names.length === 0) return unread === "" ? [] : [WHICH]
  return [reached(names), offline(names, "sooner or later"), ...(unread === "" ? [] : [MORE])]
}

// Until when the hosts are offline that Darkpanel loses with a device: the one that it is, or,
// with the controller's own host, all whose agents dial the address that this has there.
const OFFLINE = {
  "sign-out": { itself: "until it is signed in again on the host itself", others: "until this host is signed in again" },
  delete: { itself: "until it is signed in again on the host itself", others: "until enrolled again" },
  expiry: { itself: "once it has to sign in again", others: "once this host has to sign in again" },
}

// deviceReach says which hosts Darkpanel may lose when a device leaves the network.
export function deviceReach({ id }: Pick<Device, "id">, how: keyof typeof OFFLINE, { hosts, unread }: HostOptions = NO_ANSWER): string[] {
  if (unread !== "") return ["Could not tell whether Darkpanel reaches this host through this network."]
  const host = hosts.find((h) => h.node === id)
  if (host === undefined) return []
  const controller = host.notes.includes("controller")
  const names = linked(controller ? hosts : [host])
  if (names.length === 0) return []
  return [...(controller ? ["This host runs the controller."] : []), reached(names), offline(names, OFFLINE[how][controller ? "others" : "itself"])]
}

// ---- Users

const USER_NAME = /^[a-z][a-z0-9-]{0,30}$/

export const userNameProblem = (name: string) => (USER_NAME.test(name) ? undefined : "Start with a lower-case letter, then up to 30 letters, digits and hyphens.")

export const deleteUserOf = (on: On, { id, name }: User) => change(on, "headscale.user.delete", `Delete the user ${name}`, { user: id }, `The user ${name} is deleted`)

// inUse is why a user cannot be deleted, or nothing.
export const inUse = ({ devices }: User) => (devices === 0 ? undefined : `Has ${devices} ${devices === 1 ? "device" : "devices"}`)

// ---- Keys

export const CREATE_KEY = "headscale.key.create"

// spent tells whether a key lets nobody in any more.
export const spent = ({ used, reusable, expires }: JoinKey) => passed(expires) || (used && !reusable)

export function keyPill(key: JoinKey): Pill {
  const status = spent(key) ? "off" : "ok"
  return { status, label: passed(key.expires) ? "Expired" : key.used ? "Used" : "Unused" }
}

export const revokeOf = (on: On, { id, prefix }: JoinKey) => change(on, "headscale.key.revoke", `Revoke the key ${prefix}…`, { key: id }, "The key is revoked")

export const isKey = (key: string) => /^hskey-auth-[A-Za-z0-9_-]+$/.test(key)

// loginCommand signs a laptop in at a server, with a key when there is one. Whoever copies it
// runs what the server's host sent, so a host that sent anything but an address and a key gets
// no command: one that was broken into would take the laptop with it.
export function loginCommand({ url }: Pick<Server, "url">, key?: string): string | undefined {
  if (!isAddress(url) || (key !== undefined && !isKey(key))) return undefined
  return `tailscale login --login-server ${url}${key === undefined ? "" : ` --auth-key ${key}`}`
}

// ---- Relays

const FIRST_REGION = 900
const REGION_CODE = /^[A-Za-z0-9][A-Za-z0-9-]{0,31}$/

// relayChoices is the list with these DERP servers. One that is in it keeps its region, and a
// new one gets that of the tailnet, or the first that is free under its host's name.
export function relayChoices(chosen: Pick<DerpServerView, "hostId" | "host" | "regionId" | "regionCode">[], present: Relay[]): RelayChoice[] {
  const list = present.filter((r) => chosen.some((c) => c.hostId === r.hostId)).map(({ hostId, regionId, code, name }): RelayChoice => ({ hostId, regionId, code, name }))
  for (const { hostId, host, regionId: published, regionCode } of chosen) {
    if (list.some((r) => r.hostId === hostId)) continue
    const taken = (id: number) => list.some((r) => r.regionId === id)
    let regionId = published === 0 || taken(published) ? FIRST_REGION : published
    while (taken(regionId)) regionId++
    const code = [regionCode, host.toLowerCase().replace(/[^a-z0-9-]/g, "-")].find((c) => REGION_CODE.test(c) && list.every((r) => r.code !== c)) ?? `relay-${regionId}`
    list.push({ hostId, regionId, code, name: host.slice(0, 64) })
  }
  return list
}

export const relaysOf = ({ hostId, domain }: Pick<Server, "hostId" | "domain">, tailscale: boolean, relays: RelayChoice[]): ServerReview => ({
  hostId, action: "headscale.relays.set", title: `Change the relays of ${domain}`, input: { hostId, tailscale, relays }, note: RESTARTS, done: `The relays of ${domain} are changed`, unchanged: "The relays are as they were before.",
})
