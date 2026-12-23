import { useStanding } from "./headscale"
import { serverReach } from "./manage"
import { Warning } from "./parts"
import type { HostOptions } from "./types"

const ASKING = "Asking the hosts, up to 10 s"

export interface ReachProps {
  standing: Pick<ReturnType<typeof useStanding>, "data" | "isError" | "isFetching">
  // What there is to say of the hosts, which are undefined when they could not be read.
  lines: (hosts: HostOptions | undefined) => string[]
}

// Reach says in a form which hosts Darkpanel may lose with the change that it asks for, once
// the hosts have answered.
export function Reach({ standing: { data, isError, isFetching }, lines }: ReachProps) {
  const said = isFetching ? [] : lines(isError ? undefined : data)
  return (
    <div role="status" className="empty:hidden">
      {isFetching ? <p className="text-sm text-muted-foreground">{ASKING}</p> : said.length > 0 && <Warning lines={said} />}
    </div>
  )
}

// Unpublishing is what to know before a server that is to be removed is no longer published.
export function Unpublishing({ hostId }: { hostId: string }) {
  const { data, isError, isFetching } = useStanding(hostId)
  const said = isFetching ? [ASKING] : serverReach(isError ? undefined : data)
  return (
    <div role="status" className="flex flex-col gap-1 wrap-anywhere">
      <p>Step 1 of 2. No device reaches the server from then on.</p>
      {said.map((line) => (
        <p key={line}>{line}</p>
      ))}
    </div>
  )
}
