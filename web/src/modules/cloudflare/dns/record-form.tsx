import { useId, useRef, useState } from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { ApiError, HOSTS_QUERY_KEY, listHosts, readResource } from "@/api/client"
import { FormDialog } from "@/components/form-dialog"
import { Refusal } from "@/components/refusal"
import { inWords } from "@/lib/dns-refusal"
import { useFormPlan } from "@/lib/form-plan"
import { visible } from "@/lib/visible"
import type { Summary } from "@/modules/hostinfo/types"
import { noAddressText, reviewOf, type AddressedHost, type NoAddress, type RecordReview } from "./dns"
import { HostAddress } from "./host-address"
import { draftOf, inputOf, NEW_RECORD, shownFields, wrongNumbers, type RecordDraft, type RecordErrors } from "./record-draft"
import { RecordFields } from "./record-fields"
import type { DnsRecord, Zone } from "./types"

const ofFamily = (type: string, addresses: string[]) => addresses.filter((a) => a.includes(":") === (type === "AAAA"))

// whyNone is why a host that answered with summary, or failed, gave no address of the
// kind; undefined when it gave one.
function whyNone(type: string, summary: Summary | undefined, error: Error | null): NoAddress | undefined {
  if (error !== null) return error instanceof ApiError && error.code === "module.unavailable" ? "off" : "failed"
  if (summary === undefined) return undefined
  if (summary.publicAddresses === undefined) return "old"
  if (summary.publicAddresses === null) return "unread"
  return ofFamily(type, summary.publicAddresses).length === 0 ? "none" : undefined
}

export interface RecordFormProps {
  zone: Zone
  // The record to change; undefined for a new one.
  record?: DnsRecord
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: RecordReview) => void
}

// RecordForm asks for a new record, or for the changes to one, and plans them.
export function RecordForm({ zone, record, hidden, onCancel, onReview }: RecordFormProps) {
  const id = useId()
  const kind = record === undefined ? "create" : "update"
  const [draft, setDraft] = useState(() => (record === undefined ? NEW_RECORD : draftOf(record, zone)))
  // What the form itself finds wrong; same is a change that changes nothing.
  const [found, setFound] = useState<{ errors: RecordErrors; same: boolean }>({ errors: {}, same: false })
  const { type } = draft
  const plan = useFormPlan({
    action: `cloudflare.record.${kind}`,
    fields: shownFields(draft, zone, record),
    explain: inWords,
    onPlanned: (made, input) => {
      // The controller also finds that nothing changes when it is only written in another way.
      if (kind === "update" && made.diff.length === 0) setFound({ errors: {}, same: true })
      else onReview(reviewOf(kind, type, record?.name ?? String(input.name), { input, plan: made, record }))
    },
  })
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const asker = useRef<HTMLButtonElement>(null)
  const asked = useMutation({ mutationFn: (host: AddressedHost) => readResource<Summary>(host.id, "hostinfo", "summary") })
  const why = whyNone(type, asked.data, asked.error)

  function change(part: Partial<RecordDraft>) {
    setDraft((now) => ({ ...now, ...part }))
    setFound({ errors: {}, same: false })
    plan.forget()
    // What the host was asked for is no address of the new kind.
    if (part.type !== undefined) asked.reset()
  }

  function ask(host: AddressedHost) {
    asked.mutate(host, {
      onSuccess: ({ publicAddresses }) => {
        const [address] = ofFamily(type, publicAddresses ?? [])
        const field = document.getElementById(`${id}-content`) as HTMLInputElement | null
        // What was typed meanwhile stays, and so does what is under review by now.
        if (address === undefined || field?.value !== draft.content) return
        change({ content: address })
        // Whoever went on to another field meanwhile stays there.
        const active = document.activeElement
        if (active === asker.current || active === document.body || active?.closest("[role=menu]")) field.focus()
      },
    })
  }

  function submit(form: HTMLFormElement) {
    const errors = wrongNumbers(draft)
    const wrong = Object.keys(errors).length > 0
    const input = wrong ? null : inputOf(draft, zone, record)
    setFound({ errors, same: !wrong && input === null })
    plan.submit(form, input)
  }

  const { "": unplaced, newName, ...refused } = plan.refused
  const answered = asked.data && { host: asked.variables!.name, addresses: ofFamily(type, asked.data.publicAddresses ?? []) }
  const offered = hosts.data?.hosts.filter((h) => h.state === "enrolled") ?? []
  return (
    <FormDialog
      title={record === undefined ? "Add record" : `Edit ${visible(record.name)}`}
      description="Nothing is written before you have reviewed the change."
      hidden={hidden}
      busy={plan.busy}
      refused={found.same ? "Nothing to change." : unplaced !== undefined && <Refusal text={unplaced} />}
      onCancel={onCancel}
      onSubmit={submit}
    >
      <RecordFields
        id={id}
        zone={zone}
        draft={draft}
        record={record}
        errors={{ ...refused, ...(newName !== undefined && { name: newName }), ...found.errors }}
        onChange={change}
        below={
          offered.length > 0 && (
            <HostAddress
              button={asker}
              hosts={offered}
              asking={asked.isPending ? asked.variables.name : undefined}
              answered={answered}
              trouble={why && noAddressText(why, asked.variables!.name, type)}
              value={draft.content}
              onAsk={ask}
              onAddress={(content) => change({ content })}
            />
          )
        }
      />
    </FormDialog>
  )
}
