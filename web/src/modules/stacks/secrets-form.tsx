import { useRef, useState, type ReactNode, type SyntheticEvent } from "react"
import { useQuery } from "@tanstack/react-query"
import { Undo2, X } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { CheckField, FormDialog, TextField } from "@/components/form-dialog"
import { ReadState } from "@/components/section"
import { severalLines } from "@/lib/form"
import { useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import { envNameProblem, envValueProblem, stackQuery, type Stack, type StackDetail } from "./stacks"

const SECRETS = "stacks.stack.set-secrets"
const MASKED = "Values are masked and never shown again after you save."

type Saved = Pick<StackDetail, "envNames" | "credentials">

const NOTHING: Saved = { envNames: [], credentials: false }

interface Pair {
  id: number
  name: string
  value: string
  // Whether the last paste into the value had several lines.
  several?: boolean
}

const SEVERAL = "The pasted text has several lines and was left out: a value is one line"

const ROW = "grid grid-cols-[minmax(0,1fr)_minmax(0,1fr)_2.25rem] items-center gap-2"

interface PairInputProps {
  id: string
  label: string
  value: string
  error?: string
  secret?: boolean
  placeholder?: string
  autoFocus?: boolean
  onChange: (value: string) => void
  // A text of several lines was pasted and left out.
  onSeveral?: () => void
}

function PairInput({ id, label, value, error, secret = false, placeholder, autoFocus, onChange, onSeveral }: PairInputProps) {
  // A value is never shown again, so a pasted key would be stored broken.
  function insert(e: SyntheticEvent, data: DataTransfer) {
    if (onSeveral === undefined || !severalLines(data)) return
    e.preventDefault()
    onSeveral()
  }
  return (
    <Input
      id={id}
      type={secret ? "password" : undefined}
      autoComplete={secret ? "new-password" : "off"}
      autoFocus={autoFocus}
      spellCheck={false}
      className="font-mono text-xs"
      aria-label={label}
      placeholder={placeholder}
      value={value}
      aria-invalid={error !== undefined}
      aria-describedby={error !== undefined ? `${id}-note` : undefined}
      onChange={(e) => onChange(e.target.value)}
      onPaste={(e) => insert(e, e.clipboardData)}
      onDrop={(e) => insert(e, e.dataTransfer)}
    />
  )
}

function PairError({ id, error }: { id: string; error?: string }) {
  if (error === undefined) return null
  return (
    <p id={`${id}-note`} className="col-span-full text-sm wrap-anywhere text-destructive-text">
      {error}
    </p>
  )
}

function IconButton({ label, onClick, children }: { label: string; onClick: () => void; children: ReactNode }) {
  return (
    <Button type="button" variant="ghost" size="icon" aria-label={label} onClick={onClick}>
      {children}
    </Button>
  )
}

export interface SecretsFormProps {
  hostId: string
  stack: Pick<Stack, "name" | "auth">
  // The step after this one, while the stack is being added.
  onNext?: () => void
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: Review) => void
}

// SecretsForm sets and removes a stack's env values and its HTTPS sign-in
// (UX-7). No read returns a value, so a saved one shows as its name.
export function SecretsForm(props: SecretsFormProps) {
  const { hostId, stack, onNext, onCancel } = props
  const detail = useQuery(stackQuery(hostId, stack.name))
  if (onNext !== undefined) {
    // A new stack holds nothing until it was read since: the cache may still
    // have an earlier stack of its name.
    return <Secrets {...props} title="Stack secrets" saved={detail.isFetchedAfterMount ? (detail.data ?? NOTHING) : NOTHING} />
  }
  const title = `Edit secrets of ${stack.name}`
  if (detail.data !== undefined) return <Secrets {...props} title={title} saved={detail.data} />
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onCancel())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{MASKED}</DialogDescription>
        </DialogHeader>
        <ReadState what="the secrets" read={detail} />
      </DialogContent>
    </Dialog>
  )
}

interface Draft {
  user: string
  token: string
  // Whether the stored user and token go.
  forget: boolean
  // New values of saved names, and the saved names to remove.
  typed: Map<string, string>
  removed: string[]
  // The saved names whose last pasted value had several lines.
  several: string[]
  added: Pair[]
}

function Secrets({ hostId, stack: { name, auth }, saved, title, onNext, hidden, onCancel, onReview }: SecretsFormProps & { saved: Saved; title: string }) {
  const [draft, setDraft] = useState<Draft>({ user: "", token: "", forget: false, typed: new Map(), removed: [], several: [], added: [{ id: 0, name: "", value: "" }] })
  const [submitted, setSubmitted] = useState(false)
  const addButton = useRef<HTMLButtonElement>(null)
  const plan = useFormPlan({
    action: SECRETS,
    hostId,
    fields: ["httpsUser", "httpsToken"],
    // The plan holds the values, so the review is not given them.
    onPlanned: (made) => onReview({ action: SECRETS, title: `Save the secrets of ${name}`, input: { name }, done: `Secrets of ${name} saved`, plan: made, next: onNext }),
  })
  const { user, token, typed, removed, several, added } = draft

  const removeEnv = saved.envNames.filter((n) => removed.includes(n))
  const replaced = saved.envNames.filter((n) => !removed.includes(n) && (typed.get(n) ?? "") !== "")
  const pairs = added.filter((p) => p.name !== "" || p.value !== "" || p.several)
  const valueProblem = (p: Pair) => {
    if (p.several) return SEVERAL
    return p.value === "" ? "Enter a value" : envValueProblem(p.value)
  }
  const problemsOf = (p: Pair) =>
    pairs.includes(p) ? { name: envNameProblem(p.name, [...saved.envNames, ...pairs.filter((o) => o !== p).map((o) => o.name)]), value: valueProblem(p) } : {}
  const savedProblem = (n: string) => {
    if (removed.includes(n)) return undefined
    return several.includes(n) ? SEVERAL : envValueProblem(typed.get(n) ?? "")
  }

  const clearHttps = saved.credentials && draft.forget
  const signsIn = auth === "token" && !clearHttps
  // Without a user and token the first fetch of a new stack cannot succeed.
  const needed = signsIn && onNext !== undefined && !saved.credentials
  const userProblem = signsIn && user === "" && (needed || token !== "") ? "Enter the user" : undefined
  const tokenProblem = signsIn && token === "" && (needed || user !== "") ? "Enter the token" : undefined
  const credentials = signsIn && user !== "" && token !== ""

  const problems = [userProblem, tokenProblem, ...saved.envNames.map(savedProblem), ...pairs.flatMap((p) => Object.values(problemsOf(p)))]
  const sound = problems.every((p) => p === undefined)
  const nothing = sound && pairs.length + replaced.length + removeEnv.length === 0 && !credentials && !clearHttps

  function input(): Record<string, unknown> {
    const env = [...replaced.map((n) => [n, typed.get(n)]), ...pairs.map((p) => [p.name, p.value])]
    return {
      name,
      ...(env.length > 0 && { env: Object.fromEntries(env) as Record<string, string> }),
      ...(removeEnv.length > 0 && { removeEnv }),
      ...(credentials && { httpsUser: user, httpsToken: token }),
      ...(clearHttps && { clearHttps }),
    }
  }

  function set(change: Partial<Draft>) {
    setDraft((d) => ({ ...d, ...change }))
    plan.forget()
  }
  const setPair = (id: number, change: Partial<Pair>) => set({ added: added.map((p) => (p.id === id ? { ...p, ...change } : p)) })

  let other
  if (onNext !== undefined) {
    other = (
      <Button type="button" variant="outline" onClick={needed ? onCancel : onNext}>
        {needed ? "Later" : "Skip"}
      </Button>
    )
  }

  return (
    <FormDialog
      title={title}
      description={onNext === undefined ? MASKED : `Step 2 of 3. ${MASKED}`}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""] ?? (submitted && nothing ? (onNext === undefined ? "Nothing has changed yet." : "Enter a value, or skip this step.") : undefined)}
      other={other}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, sound && !nothing ? input() : null)
      }}
    >
      {signsIn && (
        <div className="flex flex-col gap-2">
          <div className="grid gap-3 sm:grid-cols-2">
            <TextField id="stack-https-user" label="HTTPS user" value={user} error={(submitted ? userProblem : undefined) ?? plan.refused.httpsUser} onChange={(v) => set({ user: v })} />
            <TextField id="stack-https-token" label="HTTPS token" secret value={token} error={(submitted ? tokenProblem : undefined) ?? plan.refused.httpsToken} onChange={(v) => set({ token: v })} />
          </div>
          {saved.credentials && <p className="text-xs text-muted-foreground">A user and token are stored and stay unless you type others.</p>}
        </div>
      )}
      {saved.credentials && (
        <CheckField
          id="stack-https-clear"
          label="Remove the stored user and token"
          note={auth === "token" ? "Fetches fail until you store others." : "This stack signs in without them."}
          checked={draft.forget}
          onChange={(forget) => set({ forget })}
        />
      )}
      <section aria-labelledby="stack-env-title" className="flex flex-col gap-2">
        <h3 id="stack-env-title" className="text-sm font-semibold">
          Env values
        </h3>
        {onNext !== undefined && <p className="text-xs text-muted-foreground">{"Values for each ${NAME} in the Compose files. One with neither value nor default is empty."}</p>}
        <div aria-hidden className={`${ROW} text-xs text-muted-foreground`}>
          <span>Name</span>
          <span>Value</span>
        </div>
        <ul aria-label="Env values" className="flex flex-col gap-2">
          {saved.envNames.map((n) => {
            const id = `stack-env-${n}`
            const gone = removed.includes(n)
            const value = typed.get(n) ?? ""
            const error = savedProblem(n)
            return (
              <li key={n} className={ROW}>
                {/* Whole, since names often differ at their end only. */}
                <span className={`font-mono text-xs wrap-anywhere ${gone ? "text-muted-foreground line-through" : ""}`}>{n}</span>
                {gone ? (
                  <span className="text-xs text-muted-foreground">Removed when you save</span>
                ) : (
                  <PairInput
                    id={id}
                    label={`New value of ${n}`}
                    secret
                    placeholder="••••••••"
                    value={value}
                    error={error}
                    onChange={(v) => set({ typed: new Map(typed).set(n, v), several: several.filter((o) => o !== n) })}
                    onSeveral={() => set({ several: [...several, n] })}
                  />
                )}
                <IconButton label={`${gone ? "Keep" : "Remove"} ${n}`} onClick={() => set({ removed: gone ? removed.filter((r) => r !== n) : [...removed, n], several: several.filter((o) => o !== n) })}>
                  {gone ? <Undo2 aria-hidden /> : <X aria-hidden />}
                </IconButton>
                <PairError id={id} error={error} />
              </li>
            )
          })}
          {added.map((p, i) => {
            const id = `stack-env-new-${p.id}`
            const wrong = problemsOf(p)
            const nameError = submitted || p.name !== "" ? wrong.name : undefined
            const valueError = submitted || p.value !== "" || p.several ? wrong.value : undefined
            return (
              <li key={p.id} className={ROW}>
                <PairInput id={`${id}-name`} label={`Variable ${i + 1} name`} autoFocus={p.id > 0} value={p.name} error={nameError} onChange={(v) => setPair(p.id, { name: v })} />
                <PairInput
                  id={`${id}-value`}
                  label={`Variable ${i + 1} value`}
                  secret
                  value={p.value}
                  error={valueError}
                  onChange={(v) => setPair(p.id, { value: v, several: false })}
                  onSeveral={() => setPair(p.id, { several: true })}
                />
                <IconButton
                  label={`Remove variable ${i + 1}`}
                  onClick={() => {
                    addButton.current?.focus()
                    set({ added: added.filter((o) => o.id !== p.id) })
                  }}
                >
                  <X aria-hidden />
                </IconButton>
                <PairError id={`${id}-name`} error={nameError} />
                <PairError id={`${id}-value`} error={valueError} />
              </li>
            )
          })}
        </ul>
        <div>
          <Button ref={addButton} type="button" variant="outline" size="sm" onClick={() => set({ added: [...added, { id: Math.max(0, ...added.map((p) => p.id)) + 1, name: "", value: "" }] })}>
            Add value
          </Button>
        </div>
      </section>
      <p className="text-xs text-muted-foreground">No backup holds these values. Keep passwords in a password manager as well.</p>
      {onNext === undefined && <p className="text-xs text-muted-foreground">The containers see new values at the next deploy or update.</p>}
      <p className="text-xs text-muted-foreground">Saving secrets asks for your authenticator code first.</p>
    </FormDialog>
  )
}
