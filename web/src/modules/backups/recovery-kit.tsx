import { useState } from "react"
import { Copy } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { ClipboardTrigger } from "darkraise-ui/components/clipboard"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { ApiError, errorMessage } from "@/api/client"
import { SecretClipboard } from "@/components/secret-clipboard"
import type { RecoveryKit } from "./backups"
import { KEEP, kitText, revealKit } from "./kit"

function download(hostName: string, kit: RecoveryKit) {
  const url = URL.createObjectURL(new Blob([kitText(hostName, kit)], { type: "text/plain" }))
  const a = document.createElement("a")
  a.href = url
  a.download = `${hostName}-recovery-kit.txt`
  document.body.appendChild(a)
  a.click()
  a.remove()
  URL.revokeObjectURL(url)
}

function CopyField({ id, label, value }: { id: string; label: string; value: string }) {
  return (
    <SecretClipboard value={value}>
      <Label htmlFor={id}>{label}</Label>
      <div className="flex min-w-0 items-center gap-2">
        <Input
          id={id}
          readOnly
          value={value}
          className="min-w-0 flex-1 font-mono text-xs"
          // Backward, so a long value keeps its start in view.
          onFocus={(e) => e.currentTarget.setSelectionRange(0, value.length, "backward")}
        />
        <ClipboardTrigger aria-label={`Copy ${label.toLowerCase()}`} className="shrink-0">
          <Copy aria-hidden />
        </ClipboardTrigger>
      </div>
    </SecretClipboard>
  )
}

export interface RecoveryKitDialogProps {
  hostId: string
  hostName: string
  destination: string
  // null when there is no kit to show, which missing explains.
  kit: RecoveryKit | null
  missing?: string
  onClose: () => void
}

// RecoveryKitDialog shows a repository's recovery kit while it is mounted; the
// caller keeps the kit in its own state only and drops it on close. A kit
// without its password, or no kit at all, offers Reveal, which asks for an
// authenticator code.
export function RecoveryKitDialog({ hostId, hostName, destination, kit: given, missing, onClose }: RecoveryKitDialogProps) {
  const [kit, setKit] = useState(given)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function reveal() {
    setBusy(true)
    setError(null)
    try {
      setKit(await revealKit(hostId, destination))
      // Reveal goes away with the password it asked for.
      window.setTimeout(() => document.getElementById("kit-password")?.focus(), 0)
    } catch (err) {
      // The caller closed the step-up dialog.
      if (!(err instanceof ApiError && err.code === "auth.step_up_required")) setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{`Recovery kit of ${hostName}`}</DialogTitle>
          <DialogDescription>{kit === null ? missing : KEEP}</DialogDescription>
        </DialogHeader>
        {kit !== null && (
          <div className="flex min-w-0 flex-col gap-4">
            <CopyField id="kit-location" label="Location" value={kit.location} />
            {kit.password === "" ? (
              <p className="text-sm">The password is unchanged; Reveal shows it (step-up).</p>
            ) : (
              <CopyField id="kit-password" label="Password" value={kit.password} />
            )}
            <CopyField id="kit-command" label="Restore command" value={kit.restoreCommand} />
            <dl className="grid grid-cols-[8rem_1fr] gap-y-1 text-sm">
              <dt className="text-muted-foreground">Also needed</dt>
              <dd className="wrap-anywhere">{kit.alsoNeeded}</dd>
              <dt className="text-muted-foreground">restic version</dt>
              <dd className="font-mono text-xs">{kit.resticVersion}</dd>
            </dl>
          </div>
        )}
        {kit === null && <p className="text-xs text-muted-foreground">Reveal asks for your authenticator code first.</p>}
        {error !== null && (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{`Couldn't reveal the recovery kit: ${error}`}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          {kit === null ? (
            <>
              <Button variant="outline" onClick={onClose}>
                Close
              </Button>
              <Button loading={busy} onClick={() => void reveal()}>
                Reveal
              </Button>
            </>
          ) : (
            <>
              {kit.password === "" && (
                <Button variant="outline" loading={busy} onClick={() => void reveal()}>
                  Reveal
                </Button>
              )}
              <Button variant="outline" onClick={() => download(hostName, kit)}>
                Download
              </Button>
              <Button onClick={onClose}>Done</Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
