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
  createdAt: string
  s3?: { endpoint: string; bucket: string; prefix: string; region: string; accessKeyId: string; secretKeyStored: boolean } | null
  b2?: { bucket: string; prefix: string; region: string; keyId: string; applicationKeyStored: boolean } | null
  sftp?: { host: string; port: number; user: string; basePath: string; knownHosts: string; publicKey: string } | null
}

export const KIND_LABELS: Record<DestinationKind, string> = { s3: "S3", b2: "B2", sftp: "SFTP" }

export const DESTINATIONS_QUERY_KEY = ["backups", "destinations"] as const
