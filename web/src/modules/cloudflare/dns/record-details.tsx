import { useId, type ReactNode } from "react"
import { Link } from "react-router"
import { Copy } from "lucide-react"
import { ClipboardTrigger } from "darkraise-ui/components/clipboard"
import { CopyField, SecretClipboard } from "@/components/secret-clipboard"
import { formatTime } from "@/lib/format"
import { visible } from "@/lib/visible"
import { ownValue, proxyText, ttlText } from "./dns"
import { LockNote } from "./refusal"
import type { DnsRecord, Zone } from "./types"

// RecordDetails is all there is to know of a record, of any kind.
export function RecordDetails({ record, zone }: { record: DnsRecord; zone: Zone }) {
  const { id, type, priority, weight, port, target, flags, tag, ttl, comment, changeId, createdOn, modifiedOn, lock } = record
  const value = ownValue(record)
  const facts: [label: string, value: ReactNode][] = [
    ["Type", type],
    ...([["Priority", priority], ["Weight", weight], ["Port", port], ["Flags", flags]] as const).flatMap(([label, n]): [string, ReactNode][] => (n === null ? [] : [[label, n]])),
    ...([["Target", target], ["Tag", tag], [tag === "iodef" ? "Report to" : "Authority", record.value]] as const).flatMap(([label, text]): [string, ReactNode][] => (text === "" ? [] : [[label, visible(text)]])),
    ["TTL", ttlText(ttl)],
    ["Proxy", proxyText(record, zone) ?? "—"],
    ["Comment", comment === "" ? "—" : visible(comment)],
    ["Added", formatTime(createdOn)],
    ["Changed", formatTime(modifiedOn)],
  ]
  return (
    <div className="flex min-w-0 flex-col gap-4">
      {lock !== null && <LockNote lock={lock} />}
      <SecretClipboard value={value}>
        <div className="flex items-center justify-between gap-2">
          <span className="text-sm font-medium">Value</span>
          <ClipboardTrigger aria-label="Copy value">
            <Copy aria-hidden />
          </ClipboardTrigger>
        </div>
        <pre tabIndex={0} aria-label="Value" className="max-h-48 overflow-y-auto rounded-md border border-border bg-muted p-3 font-mono text-xs whitespace-pre-wrap wrap-anywhere">
          {visible(value)}
        </pre>
      </SecretClipboard>
      <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-1 text-sm">
        {facts.map(([label, fact]) => (
          <div key={label} className="contents">
            <dt className="text-muted-foreground">{label}</dt>
            <dd className="min-w-0 wrap-anywhere">{fact}</dd>
          </div>
        ))}
      </dl>
      {changeId !== "" && (
        <p className="text-sm">
          {"Added by Darkpanel. "}
          <Link to={`/changes/${encodeURIComponent(changeId)}`} className="underline underline-offset-4">
            View change
          </Link>
        </p>
      )}
      <CopyField id={useId()} label="Record ID" value={id} />
    </div>
  )
}
