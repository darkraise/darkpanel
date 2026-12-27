import { useState, type FormEvent } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { ClipboardControl, ClipboardInput, ClipboardLabel, ClipboardTrigger } from "darkraise-ui/components/clipboard"
import { BusyButton } from "@/components/busy-button"
import { FieldProblem } from "@/components/field-problem"
import { SecretClipboard } from "@/components/secret-clipboard"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { RadioGroup, RadioGroupItem } from "darkraise-ui/components/radio-group"
import { TOKENS_QUERY_KEY, applyPlan, changeError, errorMessage, planAction } from "@/api/client"
import type { NewToken, Scope } from "@/api/types"
import { focusFirstInvalid } from "@/lib/focus-invalid"
import { whole } from "@/lib/form"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"

const SCOPES: Array<{ value: Scope; label: string; description: string }> = [
  { value: "read", label: "Read", description: "Reads hosts, resources, changes and the audit log." },
  { value: "operate", label: "Operate", description: "Also plans and applies module changes on hosts." },
  { value: "admin", label: "Admin", description: "Can change everything: users, hosts, restores, stored credentials and tokens." },
]

export function CreateTokenDialog() {
  const client = useQueryClient()
  // Only an admin can create a token with the admin scope.
  const admin = isAdmin(useSession().session)
  const [open, setOpen] = useState(false)
  const [scope, setScope] = useState<Scope>("read")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [problems, setProblems] = useState<{ name?: string; days?: string }>({})
  const [created, setCreated] = useState<NewToken | null>(null)

  // Closing forgets the token, so it is shown exactly once. While a creation
  // is in flight the dialog cannot be closed, so its token can neither be
  // lost nor land in a later opening.
  function onOpenChange(next: boolean) {
    if (!next && busy) return
    setOpen(next)
    if (!next) {
      setScope("read")
      setError(null)
      setProblems({})
      setCreated(null)
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy) return
    const form = new FormData(event.currentTarget)
    const name = String(form.get("name") ?? "").trim()
    const days = whole(String(form.get("expiresInDays") ?? "").trim(), 1, 365)
    const wrong = {
      ...(name === "" && { name: "Enter a name" }),
      ...(days === null && { days: "Enter a whole number of days from 1 to 365." }),
    }
    setProblems(wrong)
    if (days === null || name === "") {
      setError(null)
      focusFirstInvalid(event.currentTarget)
      return
    }
    setBusy(true)
    setError(null)
    try {
      const plan = await planAction("core.token.create", 1, {
        name,
        scope,
        expiresInDays: days,
      })
      const change = await applyPlan<NewToken>(plan)
      const failure = changeError(change)
      if (failure !== null || change.output === null) {
        setError(failure ?? "The controller returned no token.")
        return
      }
      setCreated(change.output)
      void client.invalidateQueries({ queryKey: TOKENS_QUERY_KEY })
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    // A press beside the dialog or Escape would take the new token away for good.
    <Dialog open={open} closeOnOutsidePointerDown={created === null} closeOnEscape={created === null} onOpenChange={onOpenChange}>
      <DialogTrigger asChild>
        <Button>Create token</Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{created === null ? "Create an API token" : "Token created"}</DialogTitle>
          <DialogDescription>
            {created === null
              ? "The CLI and scripts authenticate with a token instead of a password."
              : "Copy the token now. It will not be shown again."}
          </DialogDescription>
        </DialogHeader>
        {created === null ? (
          <form className="flex flex-col gap-4" noValidate onSubmit={(event) => void submit(event)}>
            <div className="flex flex-col gap-2">
              <Label htmlFor="token-name">Name</Label>
              <Input
                id="token-name"
                name="name"
                required
                maxLength={64}
                autoComplete="off"
                aria-invalid={problems.name !== undefined}
                aria-describedby={problems.name === undefined ? undefined : "token-name-error"}
              />
              <FieldProblem id="token-name-error" text={problems.name} />
            </div>
            <fieldset className="flex flex-col gap-2">
              <legend className="mb-2 text-sm font-medium">Scope</legend>
              <RadioGroup value={scope} onValueChange={(value) => setScope(value as Scope)} aria-label="Scope">
                {SCOPES.filter((s) => admin || s.value !== "admin").map((s) => (
                  <div key={s.value} className="flex items-start gap-2">
                    <RadioGroupItem id={`token-scope-${s.value}`} value={s.value} aria-describedby={`token-scope-${s.value}-help`} />
                    <div className="flex flex-col">
                      <Label htmlFor={`token-scope-${s.value}`}>{s.label}</Label>
                      <span id={`token-scope-${s.value}-help`} className="text-xs text-muted-foreground">
                        {s.description}
                      </span>
                    </div>
                  </div>
                ))}
              </RadioGroup>
            </fieldset>
            <div className="flex flex-col gap-2">
              <Label htmlFor="token-expiry">Expires after (days)</Label>
              <Input
                id="token-expiry"
                name="expiresInDays"
                type="number"
                min={1}
                max={365}
                defaultValue={90}
                required
                aria-invalid={problems.days !== undefined}
                aria-describedby={problems.days === undefined ? undefined : "token-expiry-error"}
              />
              <FieldProblem id="token-expiry-error" text={problems.days} />
            </div>
            {error !== null && (
              <Alert variant="destructive" role="alert">
                <AlertDescription>{error}</AlertDescription>
              </Alert>
            )}
            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
                Cancel
              </Button>
              <BusyButton type="submit" busy={busy}>
                Create
              </BusyButton>
            </DialogFooter>
          </form>
        ) : (
          <div className="flex flex-col gap-4">
            <SecretClipboard value={created.token}>
              <ClipboardLabel htmlFor="token-secret">Token {created.name}</ClipboardLabel>
              <ClipboardControl>
                <ClipboardInput id="token-secret" className="font-mono" />
                <ClipboardTrigger>Copy</ClipboardTrigger>
              </ClipboardControl>
            </SecretClipboard>
            <DialogFooter>
              <Button onClick={() => onOpenChange(false)}>Done</Button>
            </DialogFooter>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}
