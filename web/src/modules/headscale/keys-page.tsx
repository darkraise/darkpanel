import { useState } from "react"
import { KeyRound } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { errorMessage } from "@/api/client"
import { CheckField } from "@/components/form-dialog"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { takeChangeOutput } from "@/lib/change-output"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { useKeys, useServerReviews, when } from "./headscale"
import { KeyForm, NewKey, type MadeKey } from "./key-dialogs"
import { CREATE_KEY, keyPill, ownerText, revokeOf, spent } from "./manage"
import { AT_ONCE, ListState, More, ReviewServer, type OfServer } from "./parts"
import type { JoinKey, NewJoinKey } from "./types"

function KeysTable({ keys, live, onRevoke }: { keys: JoinKey[]; live: boolean; onRevoke: (key: JoinKey) => void }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Keys" ref={focusableScroller("Keys table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Key</TableHead>
            <TableHead>For</TableHead>
            <TableHead>Use</TableHead>
            <TableHead>State</TableHead>
            <TableHead>Expires</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {keys.map((key) => (
            <TableRow key={key.id} className={STACKED_ROW}>
              <TableCell data-label="Key" className={`font-medium ${STACKED_CELL}`}>
                <span className="font-mono text-xs">{`${key.prefix}…`}</span>
              </TableCell>
              <TableCell data-label="For" className={`h-auto max-w-[40ch] min-w-32 py-1 whitespace-normal ${STACKED_CELL}`}>
                <span className="min-w-0 wrap-anywhere @max-3xl:text-right">{ownerText(key)}</span>
              </TableCell>
              <TableCell data-label="Use" className={`whitespace-nowrap ${STACKED_CELL}`}>
                {key.reusable ? "Several times" : "Once"}
              </TableCell>
              <TableCell data-label="State" className={STACKED_CELL}>
                <StatusPill {...keyPill(key)} />
              </TableCell>
              <TableCell data-label="Expires" className={`whitespace-nowrap tabular-nums ${STACKED_CELL}`}>
                {when(key.expires)}
              </TableCell>
              <TableCell className={STACKED_CELL}>
                <div className="flex w-full justify-end">
                  <Button className="text-destructive-text" size="sm" variant="outline" disabled={!live} aria-label={`Revoke ${key.prefix}…`} onClick={() => onRevoke(key)}>
                    Revoke
                  </Button>
                </div>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

// KeysPage lists the keys that sign devices in at a server, and shows a new one the one time
// that it can be read.
export function KeysPage({ server, live }: OfServer) {
  const list = useKeys(server.hostId, live)
  const [all, setAll] = useState(false)
  const [limit, setLimit] = useState(AT_ONCE)
  const [creating, setCreating] = useState(false)
  const [made, setMade] = useState<MadeKey[]>([])
  const close = () => setCreating(false)
  const reviews = useServerReviews(close, {
    onCompleted: (id, { action }) => {
      if (action === CREATE_KEY) void take(id)
      return action === CREATE_KEY
    },
    later: ({ action }) => (action === CREATE_KEY ? "The key opens on this page when it is ready." : undefined),
  })
  // A key that comes while another dialog is open waits until that closes.
  const shown = creating || reviews.review !== null ? undefined : made[0]
  useFocusFallback(creating || reviews.review !== null || shown !== undefined)

  async function take(change: string) {
    let next: MadeKey
    try {
      next = { change, key: await takeChangeOutput<NewJoinKey>(change) }
    } catch (err) {
      next = { change, key: null, error: errorMessage(err) }
    }
    setMade((before) => (before.some((m) => m.change === change) ? before.map((m) => (m.change === change ? next : m)) : [...before, next]))
  }

  const known = list.data?.keys ?? []
  const good = known.filter((k) => !spent(k))
  const keys = all ? known : good
  const empty = list.data !== undefined && keys.length === 0
  const create = (
    <Button disabled={!live} {...{ [FALLBACK_FOCUS]: "" }} onClick={() => setCreating(true)}>
      Create key
    </Button>
  )
  return (
    <section aria-label="Keys" className="flex min-w-0 flex-col gap-4">
      <SectionHeader title="Keys" actions={empty ? undefined : create} />
      <ListState what="the keys" read={list} live={live} truncated={list.data?.truncated} />
      {(all || known.length > good.length) && (
        <CheckField
          id="hs-keys-all"
          label="Show used and expired keys"
          checked={all}
          onChange={(on) => {
            setAll(on)
            setLimit(AT_ONCE)
          }}
        />
      )}
      {empty && <EmptyState icon={<KeyRound aria-hidden />} title="No unused keys" description="Adding a host makes its own key." action={create} />}
      {keys.length > 0 && <KeysTable keys={keys.slice(0, limit)} live={live} onRevoke={(key) => reviews.open(revokeOf(server, key))} />}
      <More limit={limit} of={keys.length} thing="keys" onMore={() => setLimit((n) => n + AT_ONCE)} />
      {creating && <KeyForm server={server} hidden={reviews.review !== null} onCancel={close} onReview={reviews.open} />}
      <ReviewServer reviews={reviews} />
      {shown !== undefined && <NewKey key={shown.change} server={server} made={shown} onRetry={() => take(shown.change)} onClose={() => setMade((before) => before.filter((m) => m.change !== shown.change))} />}
    </section>
  )
}
