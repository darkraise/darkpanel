import { useState, type ReactNode } from "react"
import { Copy } from "lucide-react"
import { Clipboard, ClipboardTrigger } from "darkraise-ui/components/clipboard"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"

// darkraise-ui reports a failed copy only through a toast, and the app mounts
// no toaster; on a plain-HTTP origin the copy can fail, and the dialogs that
// use this show their secret only once.
export function SecretClipboard({ value, children }: { value: string; children: ReactNode }) {
  const [failed, setFailed] = useState(false)
  return (
    <Clipboard
      value={value}
      onCopyStatusChange={(d) => {
        if (d.copied) setFailed(false)
        else if (d.error !== undefined) setFailed(true)
      }}
    >
      {children}
      {failed && (
        <p role="alert" className="text-sm text-destructive-text">
          Copy failed. Select the text and copy it yourself.
        </p>
      )}
    </Clipboard>
  )
}

// CopyField shows a secret in a field that cannot be edited, with a button to copy it.
export function CopyField({ id, label, value }: { id: string; label: string; value: string }) {
  return (
    <SecretClipboard value={value}>
      <Label htmlFor={id} className="wrap-anywhere">
        {label}
      </Label>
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
