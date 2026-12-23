export type DestinationKind = "s3" | "b2" | "sftp"

export interface BackupDestination {
  id: string
  name: string
  kind: DestinationKind
  location: string
  credentialsVersion: number
  hosts: string[]
  outOfDate: string[]
  // The hosts with a repository here that are sent no credentials, since no
  // setup of it by an admin stands.
  credentialsWithheld?: string[]
  createdAt: string
  s3?: { endpoint: string; bucket: string; prefix: string; region: string; accessKeyId: string; secretKeyStored: boolean } | null
  b2?: { bucket: string; prefix: string; region: string; keyId: string; applicationKeyStored: boolean } | null
  sftp?: { host: string; port: number; user: string; basePath: string; knownHosts: string; publicKey: string } | null
}

export const KIND_LABELS: Record<DestinationKind, string> = { s3: "S3", b2: "B2", sftp: "SFTP" }

export const DESTINATIONS_QUERY_KEY = ["backups", "destinations"] as const
