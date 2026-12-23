import { Ban, Clock, ShieldCheck, TriangleAlert } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { BusyButton } from "@/components/busy-button"
import { InfoTip } from "@/components/visual/info-tip"
import { SectionHeader } from "@/components/visual/section-header"
import { SkeletonTiles } from "@/components/visual/skeleton-tiles"
import { StatTile } from "@/components/visual/stat-tile"
import { formatAgo } from "@/lib/format"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import { aboutCheck, failureText, headline, SEVERITIES, useCanCheck, WORST_FIRST } from "./baseline"
import { Results, type ResultsProps } from "./results"
import type { Checking, Report } from "./types"

const CHECKING: Record<Exclude<Checking, "">, string> = { waiting: "Waiting for other hosts", running: "Checking, up to 4 min" }

export interface ReportHeaderProps {
  // Undefined until it was read.
  report?: Report
  now?: number
  // Whether Check now is on its way to the controller.
  asking?: boolean
  onCheck: () => void
}

// ReportHeader says how the host stands and when it was checked, and checks it again.
export function ReportHeader({ report, now, asking = false, onCheck }: ReportHeaderProps) {
  const mayCheck = useCanCheck(report?.state)
  if (report === undefined) return <SectionHeader icon={ShieldCheck} title="Security check" />
  const { state, checking, checkedAt, failed } = report
  return (
    <SectionHeader
      icon={ShieldCheck}
      title="Security check"
      status={headline(report, now)}
      actions={
        <>
          <div className="text-sm text-muted-foreground">
            {/* No time that passes stands in here: it would be read out again with every minute. */}
            <span role="status">{checking !== "" ? CHECKING[checking] : failed !== null && <span className="sr-only">The last check failed</span>}</span>
            {checking === "" && checkedAt !== "" && <span>{`Checked ${formatAgo(checkedAt, now).toLowerCase()}`}</span>}
          </div>
          {state !== "revoked" && <InfoTip label="About the security check">{aboutCheck(report)}</InfoTip>}
          {mayCheck && (
            <BusyButton size="sm" variant="outline" busy={asking || checking !== ""} onClick={onCheck} {...{ [FALLBACK_FOCUS]: "" }}>
              Check now
            </BusyButton>
          )}
        </>
      }
    />
  )
}

export function ReportLoading() {
  return (
    <div className="flex flex-col gap-6">
      <SkeletonTiles count={4} label="Loading the security check" />
      <div aria-hidden className="flex flex-col gap-2">
        {[0, 1, 2].map((i) => (
          <Skeleton key={i} className="h-10 w-full" />
        ))}
      </div>
    </div>
  )
}

const REVOKED = "This host is revoked. It is not checked any more."

function NoReport({ report }: { report: Report }) {
  const { state, checking, failed } = report
  if (state === "revoked") return <EmptyState icon={<Ban aria-hidden />} title="Never checked" description={REVOKED} />
  if (failed !== null) return <EmptyState icon={<TriangleAlert aria-hidden />} title="The first check failed" description={failureText(report, failed)} />
  // Once it is on its way, the header says how far it is.
  const next = checking === "" ? "The first check starts as soon as the host is connected." : undefined
  return <EmptyState icon={<Clock aria-hidden />} title="Not checked yet" description={next} />
}

// ReportBody is what the last check of the host found, or why there is none.
export function ReportBody(props: ResultsProps) {
  const { report, now } = props
  const { state, checkedAt, failed, counts } = report
  if (checkedAt === "") return <NoReport report={report} />
  return (
    <>
      {state === "revoked" && (
        <Alert role="status">
          <Ban aria-hidden />
          <AlertDescription>{REVOKED}</AlertDescription>
        </Alert>
      )}
      {failed !== null && (
        <Alert variant="warning" role="note">
          <TriangleAlert aria-hidden />
          <AlertDescription className="wrap-anywhere">{`The last check failed ${formatAgo(failed.at, now).toLowerCase()}: ${failureText(report, failed)}`}</AlertDescription>
        </Alert>
      )}
      <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-4">
        {WORST_FIRST.map((s) => (
          <StatTile key={s} icon={SEVERITIES[s].icon} figure={counts[s]} caption={SEVERITIES[s].label} />
        ))}
      </div>
      <Results {...props} />
    </>
  )
}
