import { Warning } from "./parts"

// NoCommand stands in place of a command that a server's host sent something wrong for.
export function NoCommand({ host, what }: { host: string; what: "address" | "key" }) {
  const lines = what === "key" ? [`What ${host} sent is no key.`, "It is not shown, because you would run it on your device."] : [`${host} reports no valid address of this server.`, "No command is shown, because you would run it on your device."]
  return <Warning lines={lines} />
}
