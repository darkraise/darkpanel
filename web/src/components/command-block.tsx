import { useId } from "react"
import { Copy } from "lucide-react"
import { ClipboardTrigger } from "darkraise-ui/components/clipboard"
import { SecretClipboard } from "./secret-clipboard"

// CommandBlock is a command to run by hand, wrapped so that it can be read whole,
// with a button to copy it. label says what it does.
export function CommandBlock({ label, text }: { label: string; text: string }) {
  const id = useId()
  return (
    <div role="group" aria-labelledby={id} className="min-w-0">
      <SecretClipboard value={text}>
        <div className="flex items-center justify-between gap-2">
          <span id={id} className="min-w-0 text-sm font-medium wrap-anywhere">
            {label}
          </span>
          <ClipboardTrigger aria-label={`Copy: ${label}`} className="shrink-0">
            <Copy aria-hidden />
            Copy
          </ClipboardTrigger>
        </div>
        <pre className="rounded-md border border-border bg-muted p-3 font-mono text-xs whitespace-pre-wrap wrap-anywhere select-all">{text}</pre>
      </SecretClipboard>
    </div>
  )
}
