import type { Ref } from "react"
import { Link } from "react-router"
import { ArrowLeft, Globe } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { BusyButton } from "@/components/busy-button"
import { Fact } from "@/components/visual/fact"
import { SectionHeader } from "@/components/visual/section-header"
import { UsageBar } from "@/components/visual/usage-bar"
import { count, dnssecText, noticesOf, zoneState } from "./dns"
import { ReadAt, type ReadAtProps } from "./read-at"
import type { Zone, ZoneDetails } from "./types"

export function AllDomains() {
  return (
    <Link to="/cloudflare/dns" className="inline-flex items-center gap-1 self-start text-sm underline-offset-4 hover:underline">
      <ArrowLeft aria-hidden className="size-4" />
      All domains
    </Link>
  )
}

export interface ZoneHeaderProps extends ReadAtProps {
  zone: Zone
  // Whether the copy of the domain is on its way.
  copying?: boolean
  addButton?: Ref<HTMLButtonElement>
  onAdd: () => void
  // Undefined while the changes could not be read.
  onChanges?: () => void
  onCopy: () => void
}

// ZoneHeader names a domain and says what can be done with it.
export function ZoneHeader({ zone, copying = false, addButton, onAdd, onChanges, onCopy, ...read }: ZoneHeaderProps) {
  return (
    <SectionHeader
      icon={Globe}
      title={zone.name}
      status={zoneState(zone)}
      actions={
        <>
          {zone.editable && (
            <Button ref={addButton} size="sm" onClick={onAdd}>
              Add record
            </Button>
          )}
          <ReadAt {...read} />
          {onChanges !== undefined && (
            <Button size="sm" variant="outline" onClick={onChanges}>
              Recent changes
            </Button>
          )}
          <BusyButton size="sm" variant="outline" busy={copying} onClick={onCopy}>
            Download a copy
          </BusyButton>
        </>
      }
    />
  )
}

export interface ZoneFactsProps {
  // Undefined when they could not be read.
  details: ZoneDetails | undefined
  // How many records the domain holds, as its records say.
  total: number
}

export function ZoneFacts({ details, total }: ZoneFactsProps) {
  const { records = null, quota = null, dnssec = "", nameServers } = details ?? {}
  return (
    <div role="group" aria-label="About the domain" className="flex flex-wrap items-center gap-x-6 gap-y-3">
      {records !== null && quota !== null ? (
        <div className="w-full sm:w-64">
          <UsageBar label="Records" used={records} total={quota} />
        </div>
      ) : (
        <Fact label="Records" value={count(total)} mono />
      )}
      <Fact label="DNSSEC" value={dnssecText(dnssec)} />
      <Fact label="Name servers" value={nameServers === undefined ? "Unknown" : nameServers.join(", ") || "None"} mono={nameServers !== undefined} />
    </div>
  )
}

// ZoneNotices say why the records of a domain cannot be changed here, or what holds for
// all of them.
export function ZoneNotices({ zone, details, total }: ZoneFactsProps & { zone: Zone }) {
  return noticesOf(zone, details?.nameServers ?? [], total).map(({ variant, sentences }) => (
    <Alert key={sentences[0]} variant={variant} role="note">
      <AlertDescription className="flex flex-col gap-1 wrap-anywhere">
        {sentences.map((s) => (
          <p key={s}>{s}</p>
        ))}
      </AlertDescription>
    </Alert>
  ))
}
