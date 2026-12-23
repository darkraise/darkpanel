import { useState, type ReactNode } from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { Globe } from "lucide-react"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { toast } from "darkraise-ui/components/sonner"
import { errorMessage } from "@/api/client"
import { Refusal } from "@/components/refusal"
import { ReviewDialog } from "@/components/review-dialog"
import { Loading, ReadState } from "@/components/section"
import { SectionHeader } from "@/components/visual/section-header"
import { failureText } from "@/lib/dns-refusal"
import { downloadText } from "@/lib/download"
import { formatTime } from "@/lib/format"
import { useFocusFallback, useMenuDialogFocus } from "@/lib/return-focus"
import { useReviews } from "@/lib/reviews"
import { visible } from "@/lib/visible"
import { ChangesList } from "./changes-list"
import { FIRST_VIEW, namesIn, reviewOf, viewWith, type RecordPick, type RecordReview } from "./dns"
import { isNotConnected, readExport, recordsRead, zoneRead } from "./reads"
import { RecordDetails } from "./record-details"
import { RecordForm } from "./record-form"
import { RecordsView } from "./records-view"
import { ReviewFailure } from "./refusal"
import { ServedBy } from "./served-by"
import type { DnsRecord } from "./types"
import { useServers } from "./use-servers"
import { AllDomains, ZoneFacts, ZoneHeader, ZoneNotices } from "./zone-view"
import { NotConnected } from "./zones-view"

type Dialogue = { kind: "add" | "changes" } | { kind: "details" | "edit"; record: DnsRecord }

function InfoDialog({ title, description, wide = false, onClose, children }: { title: string; description: string; wide?: boolean; onClose: () => void; children: ReactNode }) {
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent className={`max-h-[90dvh] overflow-y-auto ${wide ? "sm:max-w-4xl" : ""}`}>
        <DialogHeader className="pe-7">
          <DialogTitle className="wrap-anywhere">{title}</DialogTitle>
          <DialogDescription className="wrap-anywhere">{description}</DialogDescription>
        </DialogHeader>
        {children}
      </DialogContent>
    </Dialog>
  )
}

const hasProxyKind = ({ type }: DnsRecord) => type === "A" || type === "AAAA" || type === "CNAME"

// ZonePage shows a domain, id being its id or its name, and changes its records.
export function ZonePage({ id }: { id: string }) {
  const list = useQuery(recordsRead(id))
  const details = useQuery(zoneRead(id))
  const [view, setView] = useState(FIRST_VIEW)
  const [dialogue, setDialogue] = useState<Dialogue | null>(null)
  // What the record is like that was added, or got another name, until its row is shown.
  const [awaited, setAwaited] = useState<Partial<DnsRecord> | null>(null)
  const close = () => setDialogue(null)
  const reviews = useReviews<RecordReview>({
    queryKey: ["cloudflare"],
    onLeave: close,
    onCompleted: (changeId, { kind, record, input }) => {
      if (kind === "create") setAwaited({ changeId })
      else if (input.newName !== undefined) setAwaited({ id: record?.id, name: String(input.newName) })
      return false
    },
    explain: (failure) => <Refusal text={failureText(failure)} />,
  })
  const { review } = reviews
  const { trigger: addButton, pick: open } = useMenuDialogFocus(setDialogue)
  const add = () => open({ kind: "add" })
  useFocusFallback(dialogue !== null || review !== null)
  const copy = useMutation({
    mutationFn: () => readExport(id),
    onSuccess: ({ zone, text, readAt }) => downloadText(`${zone.name}-${readAt.slice(0, 10)}.txt`, text),
    onError: (err) => toast.error("Couldn't download a copy", { description: errorMessage(err) }),
  })
  const changed = review?.record
  const servers = useServers(changed !== undefined && hasProxyKind(changed) ? changed.name : null)

  const shown = awaited && list.data?.records.find((r) => (Object.keys(awaited) as (keyof DnsRecord)[]).every((field) => r[field] === awaited[field]))
  if (shown && list.data) {
    setAwaited(null)
    setView(viewWith(shown, list.data.records, list.data.zone, view))
  }

  if (list.data === undefined || isNotConnected(list.error)) {
    return (
      <>
        <AllDomains />
        <SectionHeader icon={Globe} title="Domain" />
        {isNotConnected(list.error) ? <NotConnected /> : <ReadState what="the records" read={list} loading={<Loading label="Loading records" />} />}
      </>
    )
  }
  const { zone, records, total, readAt } = list.data
  const form = dialogue?.kind === "add" || dialogue?.kind === "edit"

  function pick(record: DnsRecord, what: RecordPick) {
    if (what !== "delete") return setDialogue({ kind: what, record })
    const { type, name } = record
    reviews.open(reviewOf("delete", type, namesIn(records)(record), { input: { zone: zone.id, record: record.id, name }, record }))
  }

  return (
    <>
      <AllDomains />
      <ZoneHeader
        zone={zone}
        at={readAt}
        busy={list.isFetching || details.isFetching}
        copying={copy.isPending}
        addButton={addButton}
        onAdd={add}
        onRefresh={() => void Promise.all([list.refetch(), details.refetch()])}
        onChanges={details.data && (() => setDialogue({ kind: "changes" }))}
        onCopy={() => copy.mutate()}
      />
      <ReadState what="the records" read={list} />
      <ZoneNotices zone={zone} details={details.data} total={total} />
      <ReadState what="the facts of the domain" read={details} loading={<Skeleton className="h-10 w-full" />} />
      {!details.isPending && <ZoneFacts details={details.data} total={total} />}
      <RecordsView list={list.data} view={view} onView={setView} onPick={pick} onAdd={add} />
      {dialogue?.kind === "details" && (
        <InfoDialog title={visible(dialogue.record.name)} description={`DNS record of ${zone.name}`} onClose={close}>
          <RecordDetails record={dialogue.record} zone={zone} />
        </InfoDialog>
      )}
      {dialogue?.kind === "changes" && details.data && (
        <InfoDialog wide title="Recent changes" description={`The newest changes of the records of ${zone.name}, read ${formatTime(details.data.readAt)}`} onClose={close}>
          <ReadState what="the newest changes" read={details} />
          <ChangesList changes={details.data.changes} />
        </InfoDialog>
      )}
      {form && <RecordForm zone={zone} record={dialogue.kind === "edit" ? dialogue.record : undefined} hidden={review !== null} onCancel={close} onReview={reviews.open} />}
      <ReviewDialog
        reviews={reviews}
        note={changed !== undefined && servers.serving.length + servers.unasked.length > 0 && <ServedBy name={changed.name} {...servers} />}
        refusal={(failure) => <ReviewFailure failure={failure} />}
      />
    </>
  )
}
