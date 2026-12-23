import { useRef } from "react"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { KeyRound, Trash2 } from "lucide-react"
import { ApiError } from "@/api/client"
import { LeavingButton } from "@/components/busy-button"
import { ReadState } from "@/components/section"
import type { Status } from "@/components/visual/status"
import { StatusPill } from "@/components/visual/status-pill"
import { formatAgo } from "@/lib/format"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, STACKED_WIDE_CELL } from "@/lib/table"
import { useFailure, type Read } from "@/lib/use-failure"
import { HUB, registryName } from "./registry-name"
import { NEW_SIGN_IN, type SignInTarget } from "./registries"
import type { RegistrySignIn } from "./types"

// What a registry last answered to a sign-in: the pill, whether its time stands below
// it, and what follows from it.
const ANSWERS: Record<RegistrySignIn["state"], { status: Status; label: string; timed?: boolean; lines?: string[] }> = {
  accepted: { status: "ok", label: "Accepted", timed: true },
  unchecked: {
    status: "off",
    label: "Not checked",
    lines: ["This registry takes any password, or did not say whether it looks at them.", "A wrong one shows only at a pull.", "Update checks may not work here."],
  },
  refused: { status: "error", label: "Refused", timed: true, lines: ["Not used while refused.", "A check asks again, every 15 minutes at most."] },
  unreadable: { status: "error", label: "Unreadable", lines: ["Darkpanel cannot read the stored password.", "Sign in again."] },
}

// Name cuts a text after two lines, which only the longest names need.
function Name({ text }: { text: string }) {
  return (
    <span title={text} className="line-clamp-2 max-w-[30ch] font-mono text-xs whitespace-normal wrap-break-word">
      {text}
    </span>
  )
}

interface SignInRowProps {
  signIn: RegistrySignIn
  onReplace: () => void
  onRemove: () => void
}

function SignInRow({ signIn: { registry, user, setAt, state, stateAt }, onReplace, onRemove }: SignInRowProps) {
  const { status, label, timed = false, lines = [] } = ANSWERS[state]
  return (
    <TableRow className={STACKED_ROW}>
      <TableCell data-label="Registry" className={STACKED_CELL}>
        <div className="flex flex-col items-start gap-0.5 @max-3xl:items-end">
          {registry === HUB && registryName(registry)}
          <Name text={registry} />
        </div>
      </TableCell>
      <TableCell data-label="User" className={STACKED_CELL}>
        <Name text={user} />
      </TableCell>
      <TableCell data-label="Last answer" className={`min-w-40 whitespace-normal ${STACKED_WIDE_CELL}`}>
        <div className="flex flex-col items-start gap-1">
          <StatusPill status={status} label={label} />
          {[...(timed ? [formatAgo(stateAt)] : []), ...lines].map((line) => (
            <span key={line} className="text-xs text-muted-foreground">
              {line}
            </span>
          ))}
        </div>
      </TableCell>
      <TableCell data-label="Signed in" className={STACKED_CELL}>
        {formatAgo(setAt)}
      </TableCell>
      <TableCell className={STACKED_CELL}>
        <div className="flex flex-wrap gap-2 @max-3xl:w-full @max-3xl:justify-end">
          <Button size="sm" variant="outline" aria-label={`Replace the sign-in to ${registryName(registry)}`} onClick={onReplace}>
            <KeyRound aria-hidden />
            Replace
          </Button>
          <Button size="sm" variant="outline" aria-label={`Remove the sign-in to ${registryName(registry)}`} onClick={onRemove}>
            <Trash2 aria-hidden />
            Remove
          </Button>
        </div>
      </TableCell>
    </TableRow>
  )
}

export interface RegistriesTabProps {
  read: Read & { data: { registries: RegistrySignIn[] } | undefined }
  onSignIn: (target: SignInTarget) => void
  onRemove: (registry: string) => void
}

// RegistriesTab lists the registries that the host is signed in to, for an admin, and signs
// it in and out.
export function RegistriesTab({ read, onSignIn, onRemove }: RegistriesTabProps) {
  const failure = useFailure(read)
  const button = useRef<HTMLButtonElement>(null)
  const add = { children: "Sign in to a registry", onClick: () => onSignIn(NEW_SIGN_IN), [FALLBACK_FOCUS]: "" }
  const signIns = read.data?.registries
  if (signIns === undefined && failure instanceof ApiError && failure.code === "module.unavailable") {
    return <EmptyState icon={<KeyRound aria-hidden />} title="Agent too old" description="Update the agent on this host to use registry sign-ins." />
  }
  let list
  if (signIns?.length === 0) {
    list = (
      <EmptyState
        icon={<KeyRound aria-hidden />}
        title="No registry sign-ins"
        description="Public images need none. Sign in to pull private images on this host."
        // The first sign-in puts the list with a button of its own here.
        action={<LeavingButton busy={false} next={button} {...add} />}
      />
    )
  } else if (signIns !== undefined) {
    list = (
      <>
        <div className="flex justify-end">
          <Button ref={button} {...add} />
        </div>
        <div className={STACKED_FRAME}>
          <Table aria-label="Registry sign-ins" className={STACKED_TABLE}>
            <TableHeader className={STACKED_HEAD}>
              <TableRow>
                <TableHead>Registry</TableHead>
                <TableHead>User</TableHead>
                <TableHead>Last answer</TableHead>
                <TableHead>Signed in</TableHead>
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className={STACKED_BODY}>
              {signIns.map((s) => (
                <SignInRow
                  key={s.registry}
                  signIn={s}
                  onReplace={() => onSignIn({ registry: s.registry, user: s.user, replace: true })}
                  onRemove={() => onRemove(s.registry)}
                />
              ))}
            </TableBody>
          </Table>
        </div>
      </>
    )
  }
  return (
    <div className="flex flex-col gap-4">
      <ReadState what="the registry sign-ins" read={read} />
      {list}
    </div>
  )
}
