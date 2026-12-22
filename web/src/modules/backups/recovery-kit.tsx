import { Copy } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { ClipboardTrigger } from "darkraise-ui/components/clipboard"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { SecretClipboard } from "@/components/secret-clipboard"
import type { RecoveryKit } from "./backups"
import { KEEP, kitText } from "./kit"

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

// RecoveryKitDialog shows a repository's recovery kit while it is mounted; the
// caller keeps the kit in its own state only and drops it on close.
export function RecoveryKitDialog({ hostName, kit, onClose }: { hostName: string; kit: RecoveryKit; onClose: () => void }) {
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{`Recovery kit of ${hostName}`}</DialogTitle>
          <DialogDescription>{KEEP}</DialogDescription>
        </DialogHeader>
        <div className="flex min-w-0 flex-col gap-4">
          <CopyField id="kit-location" label="Location" value={kit.location} />
          <CopyField id="kit-password" label="Password" value={kit.password} />
          <CopyField id="kit-command" label="Restore command" value={kit.restoreCommand} />
          <dl className="grid grid-cols-[8rem_1fr] gap-y-1 text-sm">
            <dt className="text-muted-foreground">Also needed</dt>
            <dd className="wrap-anywhere">{kit.alsoNeeded}</dd>
            <dt className="text-muted-foreground">restic version</dt>
            <dd className="font-mono text-xs">{kit.resticVersion}</dd>
          </dl>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={() => download(hostName, kit)}>
            Download
          </Button>
          <Button onClick={onClose}>Done</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
