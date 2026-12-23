import { useState } from "react"
import { useSearchParams } from "react-router"
import { ReviewDialog } from "@/components/review-dialog"
import { ReadState } from "@/components/section"
import { useFocusFallback } from "@/lib/return-focus"
import { useReviews } from "@/lib/reviews"
import { AcceptDialog } from "./accept-dialog"
import { BASELINE_QUERY_KEY, itemIn, REPORT_TABS, type Item, type ReportTab } from "./baseline"
import { FindingSheet } from "./finding-sheet"
import { ReportBody, ReportHeader, ReportLoading } from "./report-view"
import { useReport } from "./use-report"

// ReportPage is the tab Security of a host: what its last check found and what to
// do about it.
export function ReportPage({ hostId }: { hostId: string }) {
  const { read, asking, check } = useReport(hostId)
  // The time of the last answer, so that each one renews the times that pass.
  const { data: report, dataUpdatedAt: now } = read

  // The tab stands in the address, so that the way back from another page leads to it.
  const [params, setParams] = useSearchParams()
  const tab = REPORT_TABS.find((t) => t === params.get("tab")) ?? "open"
  function choose(next: ReportTab) {
    setParams(next === "open" ? {} : { tab: next }, { replace: true })
  }

  const [opened, setOpened] = useState<Item | null>(null)
  // The finding that the form asks about.
  const [accepting, setAccepting] = useState<Item | null>(null)
  const reviews = useReviews({
    queryKey: BASELINE_QUERY_KEY,
    onLeave: () => {
      setAccepting(null)
      setOpened(null)
    },
  })
  const covered = accepting !== null || reviews.review !== null
  const item = opened === null || report === undefined ? undefined : itemIn(report, opened)
  // Else the sheet would open by itself when the finding comes back.
  if (opened !== null && item === undefined && !covered) setOpened(null)
  useFocusFallback(item !== undefined || covered)

  // reread shows the form's finding as it is now.
  async function reread() {
    const { data } = await read.refetch()
    if (data !== undefined) setAccepting((was) => was && (itemIn(data, was) ?? was))
  }

  function withdraw({ check, finding }: Item) {
    reviews.open({
      action: "baseline.finding.reopen",
      title: "Withdraw the acceptance",
      input: { hostId, check: check.id, object: finding?.object },
      done: "Acceptance withdrawn",
    })
  }

  return (
    <div className="flex flex-col gap-6">
      <ReportHeader report={report} now={now} asking={asking} onCheck={check} />
      <ReadState what="the security check" read={read} loading={<ReportLoading />} />
      {report !== undefined && <ReportBody report={report} now={now} tab={tab} onTab={choose} onOpen={setOpened} />}
      {report !== undefined && item !== undefined && (
        <FindingSheet item={item} of={report} now={now} covered={covered} onClose={() => setOpened(null)} onAccept={() => setAccepting(item)} onWithdraw={() => withdraw(item)} />
      )}
      {accepting?.finding !== undefined && (
        <AcceptDialog
          hostId={hostId}
          check={accepting.check.id}
          finding={accepting.finding}
          hidden={reviews.review !== null}
          onChanged={() => void reread()}
          onCancel={() => setAccepting(null)}
          onReview={reviews.open}
        />
      )}
      <ReviewDialog reviews={reviews} />
    </div>
  )
}
