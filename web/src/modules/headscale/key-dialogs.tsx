import { useState } from "react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { BusyButton } from "@/components/busy-button"
import { CommandBlock } from "@/components/command-block"
import { CheckField, FormDialog, Picker } from "@/components/form-dialog"
import { ReadState } from "@/components/section"
import { CopyField } from "@/components/secret-clipboard"
import { useFormPlan } from "@/lib/form-plan"
import { DEFAULT_TAG, refusedWhole, type ServerReview } from "./headscale"
import { CREATE_KEY, isKey, loginCommand } from "./manage"
import { NoCommand } from "./no-command"
import { TagsField } from "./tags-field"
import type { NewJoinKey, Server } from "./types"
import { useOwner } from "./use-owner"
import { useTags } from "./use-tags"

type For = "tags" | "user"

const LIVES: [seconds: string, label: string][] = [
  ["3600", "1 hour"],
  ["86400", "1 day"],
  ["604800", "7 days"],
  ["7776000", "90 days"],
]

export interface KeyFormProps {
  server: Server
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: ServerReview) => void
}

export function KeyForm({ server: { hostId, domain }, hidden, onCancel, onReview }: KeyFormProps) {
  const { users, names, owner, setOwner, gone } = useOwner(hostId)
  const choice = useTags(hostId, [DEFAULT_TAG])
  const [kind, setKind] = useState<For>("tags")
  const [reusable, setReusable] = useState(false)
  const [life, setLife] = useState(LIVES[0]![0])
  const [ephemeral, setEphemeral] = useState(false)
  const [submitted, setSubmitted] = useState(false)

  const plan = useFormPlan({
    action: CREATE_KEY,
    hostId,
    fields: [kind],
    onPlanned: (made, input) => onReview({ hostId, agent: true, action: CREATE_KEY, title: `Create a key of ${domain}`, input, plan: made, done: "The key is there" }),
  })

  // changing is set, which also takes back what the last plan refused.
  function changing<T>(set: (value: T) => void) {
    return (value: T) => {
      set(value)
      plan.forget()
    }
  }

  function input() {
    const whose = kind === "tags" ? choice.tags.length > 0 && { tags: choice.tags } : owner !== "" && gone === undefined && { user: owner }
    return whose === false ? null : { ...whose, ...(reusable && { reusable }), ...(ephemeral && { ephemeral }), expiresInSeconds: Number(life) }
  }

  return (
    <FormDialog
      title="Create a key"
      description="It signs a device in without a code."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""] ?? refusedWhole(plan.refused, "tags")}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, input())
      }}
    >
      <Picker
        id="hs-key-for"
        label="For"
        value={kind}
        options={[
          ["tags", "Servers, by tag"],
          ["user", "A person's device", users.data !== undefined && names.length === 0 ? "Add a user first" : undefined],
        ]}
        onChange={changing((to: string) => setKind(to as For))}
      />
      {kind === "tags" ? (
        <TagsField id="hs-key-tags" of={choice} submitted={submitted} refused={plan.refused} onChange={plan.forget} />
      ) : (
        <>
          <ReadState what="the users" read={users} />
          {users.data !== undefined && (
            <Picker id="hs-key-user" label="User" value={owner} options={names.map((n): [string, string] => [n, n])} error={(submitted && owner === "" ? "Choose a user." : gone) ?? plan.refused.user} onChange={changing(setOwner)} />
          )}
        </>
      )}
      <Picker
        id="hs-key-use"
        label="Use"
        value={reusable ? "several" : "once"}
        options={[
          ["once", "Once"],
          ["several", "Several times"],
        ]}
        onChange={changing((to: string) => setReusable(to === "several"))}
      />
      <Picker id="hs-key-life" label="Works for" value={life} options={LIVES} onChange={changing(setLife)} />
      <CheckField id="hs-key-ephemeral" label="Remove the device when it goes offline" note="Once it has been offline for 30 minutes." checked={ephemeral} onChange={changing(setEphemeral)} />
    </FormDialog>
  )
}

// MadeKey is what the change that made a key left of it. The page keeps it in its own state
// only and drops it when the dialog closes.
export interface MadeKey {
  change: string
  // null when it was shown before, or could not be read, which error says.
  key: NewJoinKey | null
  error?: string
}

// NewKey shows a key the one time that it can be read.
export function NewKey({ server, made: { key, error }, onRetry, onClose }: { server: Server; made: MadeKey; onRetry: () => Promise<void>; onClose: () => void }) {
  const [busy, setBusy] = useState(false)
  const command = key === null ? undefined : loginCommand(server, key.key)

  async function retry() {
    setBusy(true)
    await onRetry()
    setBusy(false)
  }

  return (
    // A press beside the dialog would take the key away for good.
    <Dialog open closeOnOutsidePointerDown={false} closeOnEscape={false} onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>Key created</DialogTitle>
          <DialogDescription>{key !== null ? "Copy it now. It is not shown again." : error === undefined ? "It was shown already. Revoke it and create another one." : "It could not be read yet."}</DialogDescription>
        </DialogHeader>
        {key !== null && (
          <div className="flex min-w-0 flex-col gap-4">
            {isKey(key.key) && <CopyField id="hs-key" label="Key" value={key.key} />}
            {command === undefined ? <NoCommand host={server.host} what={isKey(key.key) ? "address" : "key"} /> : <CommandBlock label="Sign a device in with it" text={command} />}
          </div>
        )}
        {error !== undefined && (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{`Couldn't read the key: ${error}`}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          {error !== undefined && (
            <BusyButton variant="outline" busy={busy} onClick={() => void retry()}>
              Try again
            </BusyButton>
          )}
          <Button onClick={onClose}>Done</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
