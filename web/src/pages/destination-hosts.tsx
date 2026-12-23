import { Fragment, type ReactNode } from "react"
import { Link } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { InfoTip } from "@/components/visual/info-tip"
import { StatusPill } from "@/components/visual/status-pill"
import { hostNames, hostOf, hostStates, type BackupDestination, type NamedHost } from "@/lib/backup-destinations"
import { useHandOver, useMenuDialogFocus } from "@/lib/return-focus"

const WAY = "inline h-auto p-0 text-start text-xs whitespace-normal wrap-anywhere underline"

// OnTheHosts says what to do on each host, with a link to its Backups tab.
function OnTheHosts({ what, on, hosts }: { what: string; on: string[]; hosts: NamedHost[] | undefined }) {
  const link = (ref: string, text: string) => {
    const host = hostOf(ref, hosts)
    if (host === undefined) return text
    return (
      <Button asChild variant="link" className={WAY}>
        <Link to={`/hosts/${encodeURIComponent(host.id)}/backups`} aria-label={`${what} on ${host.name}`}>
          {text}
        </Link>
      </Button>
    )
  }
  if (on.length === 1) return link(on[0]!, what)
  return (
    <span>
      {`${what} on `}
      {hostNames(on, hosts).map((name, i) => (
        <Fragment key={name}>
          {i > 0 && ", "}
          {link(name, name)}
        </Fragment>
      ))}
    </span>
  )
}

// EditButton opens the form of the destination that needs an edit. It goes once
// the edit was made.
function EditButton({ destination, onEdit }: { destination: BackupDestination; onEdit: (d: BackupDestination) => void }) {
  const { trigger, pick } = useMenuDialogFocus(onEdit)
  useHandOver(trigger)
  const way = destination.kind === "sftp" ? "Make a new key pair" : "Enter the current key"
  return (
    <Button ref={trigger} variant="link" className={WAY} aria-label={`${way} of ${destination.name}`} onClick={() => pick(destination)}>
      {way}
    </Button>
  )
}

// State is one line: what holds, why, and what to do about it.
function State({ label, tip, children }: { label: string; tip: string; children?: ReactNode }) {
  return (
    <li className="flex flex-wrap items-center gap-x-2 text-xs">
      <span className="flex min-w-0 items-center gap-1">
        <StatusPill status="warn" label={label} />
        <InfoTip label={`About: ${label}`}>{tip}</InfoTip>
      </span>
      {children}
    </li>
  )
}

export interface DestinationHostsProps {
  destination: BackupDestination
  hosts: NamedHost[] | undefined
  onEdit: (d: BackupDestination) => void
}

// DestinationHosts names the hosts using a destination, and under them the ones
// their admin has to know something about, a line for each state.
export function DestinationHosts({ destination, hosts, onEdit }: DestinationHostsProps) {
  const { elsewhere, withheld, newer, behind } = hostStates(destination)
  const listed = (refs: string[]) => hostNames(refs, hosts).join(", ")
  const who = (refs: string[]) => (refs.length === 1 ? listed(refs) : `${refs.length} hosts`)
  return (
    <div className="flex w-max max-w-[52ch] flex-col items-start gap-1 wrap-anywhere whitespace-normal @max-3xl:w-auto @max-3xl:max-w-none">
      <span>{destination.hosts.length === 0 ? "None" : listed(destination.hosts)}</span>
      {elsewhere.length + withheld.length + newer.length + behind.length > 0 && (
        <ul className="flex flex-col gap-1">
          {elsewhere.length > 0 && (
            <State
              label={elsewhere.length === 1 ? `Repository of ${who(elsewhere)} is elsewhere` : `Repositories of ${who(elsewhere)} are elsewhere`}
              tip="This is what the host says. If the destination was moved after the backup Darkpanel was restored from, move it there again with Edit. Otherwise find out why."
            >
              <OnTheHosts what="Compare the location" on={elsewhere} hosts={hosts} />
            </State>
          )}
          {withheld.length > 0 && (
            <State
              label={`No new credentials for ${who(withheld)}`}
              tip="Only the host says that it has a repository here: Darkpanel knows of no setup by an admin that still counts. Set it up again if the host is to back up here. Revoke a host you do not know."
            >
              <OnTheHosts what="Set up again" on={withheld} hosts={hosts} />
            </State>
          )}
          {newer.length > 0 && (
            <State label={`Newer credentials on ${who(newer)}`} tip="The host says that its key is newer than the one Darkpanel holds, as after Darkpanel was restored from a backup.">
              <EditButton destination={destination} onEdit={onEdit} />
              {newer.length > 1 && <span className="text-muted-foreground">{`Newer: ${listed(newer)}`}</span>}
            </State>
          )}
          {behind.length > 0 && (
            <State label={`Credentials out of date on ${who(behind)}`} tip="Darkpanel sends the new ones as soon as it reaches the host. After it was restored from a backup, it first waits for an edit.">
              {behind.length > 1 && <span className="text-muted-foreground">{`Out of date: ${listed(behind)}`}</span>}
            </State>
          )}
        </ul>
      )}
    </div>
  )
}
