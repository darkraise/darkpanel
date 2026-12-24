// The output of the hostinfo.summary resource (schemas/hostinfo.summary).
export interface Summary {
  hostname: string
  os: { id: string; versionId: string; prettyName: string }
  kernel: string
  arch: string
  uptimeSeconds: number
  bootTime: string
  cpu: { model: string; logicalCount: number }
  memory: { totalBytes: number; availableBytes: number }
  swap: { totalBytes: number; freeBytes: number }
  // ofMachine: the host is a container, and these are those of all the machine around it.
  load: { one: number; five: number; fifteen: number; ofMachine?: boolean }
  rootFs: { totalBytes: number; availableBytes: number }
  darkpanelVersion: string
  publicAddresses?: string[] | null // null when unreadable; left out by an older agent
}
