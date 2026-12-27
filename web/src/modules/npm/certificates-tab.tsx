import { useState, type ReactNode } from "react"
import { useQuery } from "@tanstack/react-query"
import { Button } from "darkraise-ui/components/button"
import { Spinner } from "darkraise-ui/components/spinner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { BadgeCheck, Trash2 } from "lucide-react"
import { Empty } from "@/components/visual/empty"
import { Field, MarkBadges, ReadFailure } from "./list-parts"
import { readCertificateList } from "./list-replies"
import { FormDialog } from "@/components/form-frame"
import { backTo } from "@/lib/back-to"
import { NpmChange } from "./npm-change"
import { parseDomains } from "./parse"
import { npmKey, type CertificateView } from "./types"
import { Can } from "@/session/can"

interface Pending {
  action: string
  title: string
  input: Record<string, unknown>
  draft?: string // what the form held that asked for it
}

function certLabel(c: CertificateView): string {
  return c.name !== "" ? c.name : c.domains.join(", ")
}

function RequestForm({ initial, onCancel, onPlan }: { initial: string; onCancel: () => void; onPlan: (draft: string, domains: string[]) => void }) {
  const [text, setText] = useState(initial)
  const domains = parseDomains(text)

  function submit() {
    onPlan(text, domains)
  }

  return (
    <FormDialog
      title="Request a certificate"
      description="The next step shows what the request changes before anything is applied."
      hidden={false}
      filled={initial !== ""}
      missing={domains.length === 0 ? "Enter a domain" : undefined}
      onCancel={onCancel}
      onSubmit={submit}
    >
      <Field id="certificate-domains" label="Domains" value={text} onChange={setText} help="Separate several names with commas or spaces." />
    </FormDialog>
  )
}

function CertificateTable({ items, action, onRemove }: { items: CertificateView[]; action: ReactNode; onRemove: (c: CertificateView) => void }) {
  if (items.length === 0) return <Empty icon={BadgeCheck} title="No certificates" action={action} />
  return (
    <Table aria-label="Certificates">
      <TableHeader>
        <TableRow>
          <TableHead>ID</TableHead>
          <TableHead>Name</TableHead>
          <TableHead>Domains</TableHead>
          <TableHead>Expires</TableHead>
          <TableHead>Status</TableHead>
          <TableHead>
            <span className="sr-only">Actions</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {items.map((c) => (
          <TableRow key={c.id}>
            <TableCell>{c.id}</TableCell>
            <TableCell>{c.name}</TableCell>
            <TableCell>{c.domains.join(", ")}</TableCell>
            <TableCell>{c.expiresOn}</TableCell>
            <TableCell>
              <MarkBadges reserved={c.reserved} unclaimed={c.unclaimed} />
            </TableCell>
            <TableCell>
              <Can need="operate"><Button size="sm" variant="outline" aria-label={`Remove ${certLabel(c)}`} disabled={c.reserved !== ""} onClick={() => onRemove(c)}>
                <Trash2 aria-hidden />
                Remove
              </Button></Can>
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

// CertificatesTab lists the host's NPM certificates and requests or removes
// one through the change dialog.
export function CertificatesTab({ hostId }: { hostId: string }) {
  const [pending, setPending] = useState<Pending | null>(null)
  const [open, setOpen] = useState<string | null>(null)
  const query = useQuery({
    queryKey: npmKey(hostId, "certificate.list"),
    queryFn: () => readCertificateList(hostId),
  })

  // An empty list offers it itself. Before the answer it would move from under the pointer.
  const offered = query.data === undefined ? query.isError : query.data.items.length > 0
  const add = (
    <Can need="operate">
      <Button onClick={() => setOpen("")}>Request certificate</Button>
    </Can>
  )
  let content
  if (query.data === undefined) {
    content = query.isPending ? <Spinner aria-label="Loading certificates" /> : <ReadFailure error={query.error} />
  } else {
    content = (
      <>
        {query.isError && <ReadFailure error={query.error} />}
        <CertificateTable
          items={query.data.items}
          action={add}
          onRemove={(c) => setPending({ action: "npm.certificate.remove", title: `Remove certificate ${certLabel(c)}`, input: { id: c.id } })}
        />
      </>
    )
  }

  return (
    <div className="flex flex-col gap-4">
      {offered && <div className="flex justify-end">{add}</div>}
      {content}
      {open !== null && (
        <RequestForm
          initial={open}
          onCancel={() => setOpen(null)}
          onPlan={(draft, domains) => {
            setOpen(null)
            setPending({ action: "npm.certificate.request", title: `Request a certificate for ${domains.join(", ")}`, input: { domains }, draft })
          }}
        />
      )}
      <NpmChange
        hostId={hostId}
        action={pending?.action ?? "npm.certificate.request"}
        title={pending?.title ?? ""}
        input={pending?.input ?? null}
        onClose={() => setPending(null)}
        onBack={backTo(pending?.draft, (draft) => {
          setPending(null)
          setOpen(draft)
        })}
      />
    </div>
  )
}
