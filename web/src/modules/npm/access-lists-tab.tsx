import { useState, type ReactNode } from "react"
import { useQuery } from "@tanstack/react-query"
import { Button } from "darkraise-ui/components/button"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { Label } from "darkraise-ui/components/label"
import { Spinner } from "darkraise-ui/components/spinner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { Textarea } from "darkraise-ui/components/textarea"
import { ListChecks, Trash2 } from "lucide-react"
import { Empty } from "@/components/visual/empty"
import { MarkBadges, ReadFailure } from "./list-parts"
import { readAccessListList } from "./list-replies"
import { FormDialog } from "@/components/form-frame"
import { backTo } from "@/lib/back-to"
import { NpmChange } from "./npm-change"
import { parseRules } from "./parse"
import { npmKey, type AccessClientInput, type AccessListView } from "./types"
import { Can } from "@/session/can"

interface Pending {
  action: string
  title: string
  input: Record<string, unknown>
  draft?: Draft // what the form held that asked for it
}

interface Draft {
  satisfyAny: boolean
  text: string
}

const EMPTY: Draft = { satisfyAny: false, text: "" }

const RULES_HELP = "One rule per line: allow or deny, then an IP address or CIDR."

function AccessListForm({ initial, onCancel, onPlan }: { initial: Draft; onCancel: () => void; onPlan: (draft: Draft, clients: AccessClientInput[]) => void }) {
  const [satisfyAny, setSatisfyAny] = useState(initial.satisfyAny)
  const [text, setText] = useState(initial.text)
  const rules = parseRules(text)
  const refusal = !rules.ok && text.trim() !== "" ? rules.error : null

  function submit() {
    if (rules.ok) onPlan({ satisfyAny, text }, rules.clients)
  }

  return (
    <FormDialog
      title="Add an access list"
      description="The next step shows what the access list changes before anything is applied."
      hidden={false}
      filled={initial.text !== ""}
      missing={rules.ok ? undefined : text.trim() === "" ? "Enter a rule" : rules.error}
      onCancel={onCancel}
      onSubmit={submit}
    >
      <div className="flex items-center gap-2">
        <Checkbox id="accesslist-any" checked={satisfyAny} onCheckedChange={(c) => setSatisfyAny(c === true)} />
        <Label htmlFor="accesslist-any">Satisfy any rule</Label>
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="accesslist-rules">Rules</Label>
        <Textarea
          id="accesslist-rules"
          value={text}
          rows={5}
          autoComplete="off"
          aria-invalid={refusal !== null ? true : undefined}
          aria-describedby="accesslist-rules-help"
          onChange={(e) => setText(e.target.value)}
        />
        <p id="accesslist-rules-help" className="text-sm text-muted-foreground">
          {refusal ?? RULES_HELP}
        </p>
      </div>
    </FormDialog>
  )
}

function AccessListTable({ items, action, onRemove }: { items: AccessListView[]; action: ReactNode; onRemove: (a: AccessListView) => void }) {
  if (items.length === 0) return <Empty icon={ListChecks} title="No access lists" action={action} />
  return (
    <Table aria-label="Access lists">
      <TableHeader>
        <TableRow>
          <TableHead>ID</TableHead>
          <TableHead>Name</TableHead>
          <TableHead>Satisfy</TableHead>
          <TableHead>Rules</TableHead>
          <TableHead>Status</TableHead>
          <TableHead>
            <span className="sr-only">Actions</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {items.map((a) => (
          <TableRow key={a.id}>
            <TableCell>{a.id}</TableCell>
            <TableCell>{a.name}</TableCell>
            <TableCell>{a.satisfyAny ? "any rule" : "all rules"}</TableCell>
            <TableCell className="font-mono">{a.clients.map((c) => `${c.directive} ${c.address}`).join(", ")}</TableCell>
            <TableCell>
              <MarkBadges reserved={a.reserved} unclaimed={a.unclaimed} />
            </TableCell>
            <TableCell>
              <Can need="operate"><Button size="sm" variant="outline" aria-label={`Remove ${a.name}`} disabled={a.reserved !== ""} onClick={() => onRemove(a)}>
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

// AccessListsTab lists the host's NPM access lists and adds or removes one
// through the change dialog.
export function AccessListsTab({ hostId }: { hostId: string }) {
  const [pending, setPending] = useState<Pending | null>(null)
  const [open, setOpen] = useState<Draft | null>(null)
  const query = useQuery({
    queryKey: npmKey(hostId, "accesslist.list"),
    queryFn: () => readAccessListList(hostId),
  })

  // An empty list offers it itself. Before the answer it would move from under the pointer.
  const offered = query.data === undefined ? query.isError : query.data.items.length > 0
  const add = (
    <Can need="operate">
      <Button onClick={() => setOpen(EMPTY)}>Add access list</Button>
    </Can>
  )
  let content
  if (query.data === undefined) {
    content = query.isPending ? <Spinner aria-label="Loading access lists" /> : <ReadFailure error={query.error} />
  } else {
    content = (
      <>
        {query.isError && <ReadFailure error={query.error} />}
        <AccessListTable
          items={query.data.items}
          action={add}
          onRemove={(a) => setPending({ action: "npm.accesslist.remove", title: `Remove access list ${a.name}`, input: { id: a.id } })}
        />
      </>
    )
  }

  return (
    <div className="flex flex-col gap-4">
      {offered && <div className="flex justify-end">{add}</div>}
      {content}
      {open !== null && (
        <AccessListForm
          initial={open}
          onCancel={() => setOpen(null)}
          onPlan={(draft, clients) => {
            setOpen(null)
            setPending({
              action: "npm.accesslist.add",
              title: `Add an access list with ${clients.length} ${clients.length === 1 ? "rule" : "rules"}`,
              input: { satisfyAny: draft.satisfyAny, clients },
              draft,
            })
          }}
        />
      )}
      <NpmChange
        hostId={hostId}
        action={pending?.action ?? "npm.accesslist.add"}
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
