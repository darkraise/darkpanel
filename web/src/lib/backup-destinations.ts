import { readAction } from "@/api/client"
import type { Host } from "@/api/types"

export type DestinationKind = "s3" | "b2" | "sftp"

export interface BackupDestination {
  id: string
  name: string
  kind: DestinationKind
  location: string
  credentialsVersion: number
  // The names of the hosts using it. Each list below names some of them and is
  // left out when it names none, but for outOfDate.
  hosts: string[]
  // Hosts with older credentials than these.
  outOfDate: string[]
  // Hosts with newer ones, as after the controller was restored from a backup.
  newerCredentials?: string[]
  // Hosts that are sent none: no admin's setup of their repository stands.
  credentialsWithheld?: string[]
  // Hosts whose repository password the controller does not hold.
  withoutPassword?: string[]
  // Hosts that say their repository lies elsewhere than the controller has it.
  elsewhere?: string[]
  // Hosts that cannot forget their repository: they are not enrolled or do not
  // have it now.
  cannotForget?: string[]
  // Hosts with a setup here that can still complete, also of a repository that
  // is not in hosts yet.
  settingUp?: string[]
  createdAt: string
  s3?: { endpoint: string; bucket: string; prefix: string; region: string; accessKeyId: string; secretKeyStored: boolean } | null
  b2?: { bucket: string; prefix: string; region: string; keyId: string; applicationKeyStored: boolean } | null
  sftp?: { host: string; port: number; user: string; basePath: string; knownHosts: string; publicKey: string } | null
}

export const KIND_LABELS: Record<DestinationKind, string> = { s3: "S3", b2: "B2", sftp: "SFTP" }

export const DESTINATIONS_QUERY_KEY = ["backups", "destinations"] as const

// listDestinations is for fleet admins only.
export function listDestinations(): Promise<{ destinations: BackupDestination[] }> {
  return readAction("backups.destination.list", 1)
}

// isAt reports whether location is that of a host's repository at d. One on an
// SFTP server names the user it was made with, who may be another one by now.
export function isAt(d: BackupDestination, location: string): boolean {
  const anyone = (place: string) => place.replace(/^(sftp:(?:\/\/)?)[^@]*@/, "$1")
  return anyone(location).replace(/\/[^/]+$/, "") === anyone(d.location)
}

// withPort is location with the port that a place on the SFTP server of d has: restic's own
// form of the location leaves it out.
export function withPort(d: BackupDestination | undefined, location: string): string {
  const port = d?.sftp?.port ?? 22
  return port === 22 ? location : `${location} (port ${port})`
}

export type NamedHost = Pick<Host, "id" | "name">

export function hostOf(ref: string, hosts: NamedHost[] | undefined): NamedHost | undefined {
  return hosts?.find((h) => h.id === ref || h.name === ref)
}

export function hostNames(refs: string[], hosts: NamedHost[] | undefined): string[] {
  return refs.map((ref) => hostOf(ref, hosts)?.name ?? ref)
}

const without = (hosts: string[] = [], ...others: (string[] | undefined)[]) => hosts.filter((h) => !others.some((o) => o?.includes(h)))

// hostStates are the hosts at d that their admin has to know something about,
// the worst first and each under what to settle first: where its repository
// lies, before it is set up again, and that, before the age of its credentials
// matters. None is one that is not enrolled: it is sent nothing, and what it
// said last holds nothing up.
export function hostStates(d: BackupDestination) {
  return {
    elsewhere: without(d.elsewhere, d.cannotForget),
    withheld: without(d.credentialsWithheld, d.cannotForget, d.elsewhere),
    newer: without(d.newerCredentials, d.cannotForget, d.credentialsWithheld),
    behind: without(d.outOfDate, d.credentialsWithheld, d.cannotForget, d.elsewhere),
  }
}

// recipients are the hosts that an update of d sends its credentials, now or
// once they can take them: one may say later that it has its repository again,
// or have a setup that has yet to complete.
export function recipients(d: BackupDestination): string[] {
  return [...new Set([...without(d.hosts, d.credentialsWithheld), ...(d.settingUp ?? [])])]
}

// mustForget are the hosts that have to forget their repository before d can be
// deleted. A delete can give all others up.
export function mustForget(d: BackupDestination): string[] {
  return without(d.hosts, d.cannotForget, d.credentialsWithheld)
}
