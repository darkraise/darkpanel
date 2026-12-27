import { useState } from "react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { BusyButton } from "@/components/busy-button"
import { CopyField } from "@/components/secret-clipboard"
import type { NewSecret, SuperuserSecret } from "./databases"
import { JoinNetwork } from "./join-network"

// NewPassword is what the change that made a password left of it. The page
// keeps it in its own state only and drops it when the dialog closes.
export interface NewPassword {
  change: string
  instance: string
  user: string
  // null when it was shown before, or could not be read, which error says.
  secret: NewSecret | null
  error?: string
}

// PasswordDialog shows a new password the one time it can be read.
export function PasswordDialog({ made, onRetry, onReset, onClose }: { made: NewPassword; onRetry: () => Promise<void>; onReset: () => void; onClose: () => void }) {
  const { secret, error } = made
  const [busy, setBusy] = useState(false)

  async function retry() {
    setBusy(true)
    await onRetry()
    setBusy(false)
  }

  return (
    // A press beside the dialog would take the password away for good.
    <Dialog open closeOnOutsidePointerDown={false} closeOnEscape={false} onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle className="wrap-anywhere">{`Password for ${made.user} on ${made.instance}`}</DialogTitle>
          {secret !== null && <DialogDescription>This is the only time Darkpanel shows this password. Copy it now.</DialogDescription>}
        </DialogHeader>
        {secret !== null ? (
          <div className="flex min-w-0 flex-col gap-4">
            <CopyField id="db-password" label="Password" value={secret.password} />
            {secret.connectionString !== undefined && (
              <>
                <CopyField id="db-connection" label="Connection string" value={secret.connectionString} />
                <JoinNetwork />
              </>
            )}
          </div>
        ) : error !== undefined ? (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{`Couldn't read the password: ${error}`}</AlertDescription>
          </Alert>
        ) : (
          <p className="text-sm">This password was already shown. Reset the password to get a new one.</p>
        )}
        <DialogFooter>
          {secret !== null ? (
            <Button onClick={onClose}>Done</Button>
          ) : (
            <>
              <Button variant="outline" onClick={onClose}>
                Close
              </Button>
              {error !== undefined ? (
                <BusyButton busy={busy} onClick={() => void retry()}>
                  Try again
                </BusyButton>
              ) : (
                <Button onClick={onReset}>Reset password</Button>
              )}
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function SuperuserDialog({ instance, secret, onClose }: { instance: string; secret: SuperuserSecret; onClose: () => void }) {
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{`Superuser password of ${instance}`}</DialogTitle>
          <DialogDescription>{`${secret.user} can read and change every database of this instance.`}</DialogDescription>
        </DialogHeader>
        <CopyField id="db-superuser" label={`Password of ${secret.user}`} value={secret.password} />
        <DialogFooter>
          <Button onClick={onClose}>Done</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
