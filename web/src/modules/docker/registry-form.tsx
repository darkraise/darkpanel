import { useEffect, useState } from "react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { FormDialog, TextField } from "@/components/form-dialog"
import { useStepUp } from "@/components/step-up-dialog"
import { useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import { askSeconds, HUB, meantRegistry, normalizeRegistry, ofAmazon, registryName } from "./registry-name"
import { headOf, SIGN_IN, type SignInTarget } from "./registries"

export interface SignInDraft {
  registry: string
  user: string
  password: string
}

// What the token of a registry needs, in place of the note on the password.
const TOKENS: Record<string, string | undefined> = {
  [HUB]: "The token needs Repo Read-only: the default reads public images only.",
  "ghcr.io": "Use a classic token with the scope read:packages.",
  "registry.gitlab.com": "The token needs the scope read_registry.",
}

// lasting says of a user whose password a registry's own program makes how long it lasts.
function lasting(user: string, registry: string): string | undefined {
  if (user === "AWS" && ofAmazon(registry)) return "This password lasts 12 hours and is not renewed."
  if (user === "oauth2accesstoken") return "This token lasts 60 minutes and is not renewed."
}

function registryNote(registry: string): string {
  if (registry === "") return "What stands before the image's first slash; docker.io for Docker Hub"
  const goes = `The password is sent to ${registryName(registry)}.`
  const meant = meantRegistry(registry)
  return meant === undefined ? goes : `Did you mean ${meant}? ${goes}`
}

export interface SignInFieldsProps {
  // What the ids of the fields start with.
  id: string
  draft: SignInDraft
  // Whether the registry is fixed, since its sign-in is replaced.
  replace?: boolean
  why?: string
  errors?: Partial<SignInDraft>
  // Whether the registry is being asked.
  asking?: boolean
  onChange: (part: Partial<SignInDraft>) => void
}

// SignInFields is what the form of a sign-in holds.
export function SignInFields({ id, draft, replace = false, why, errors = {}, asking = false, onChange }: SignInFieldsProps) {
  const registry = normalizeRegistry(draft.registry).registry ?? ""
  return (
    <>
      {why !== undefined && <p className="text-sm wrap-anywhere">{why}</p>}
      {replace ? (
        <div className="flex flex-col gap-2 text-sm">
          <span className="font-medium">Registry</span>
          <span className="font-mono text-xs wrap-anywhere">{draft.registry}</span>
        </div>
      ) : (
        <TextField id={`${id}-registry`} label="Registry" value={draft.registry} error={errors.registry} note={registryNote(registry)} onChange={(v) => onChange({ registry: v })} />
      )}
      <TextField id={`${id}-user`} label="User" value={draft.user} error={errors.user} note={lasting(draft.user.trim(), registry)} onChange={(v) => onChange({ user: v })} />
      <TextField
        id={`${id}-password`}
        label="Password or token"
        secret
        value={draft.password}
        error={errors.password}
        note={TOKENS[registry] ?? "Never shown again after you save."}
        onChange={(v) => onChange({ password: v })}
      />
      <Alert role="note">
        <AlertDescription className="flex flex-col gap-1">
          <span>Whoever writes a stack or Compose file for this host can run every image it can read.</span>
          <span>That includes untrusted Git stacks.</span>
          <span>Use an account or token that reads only what this host needs.</span>
          {registry === HUB && <span>Docker Hub counts the pulls and checks of all hosts with this account together.</span>}
        </AlertDescription>
      </Alert>
      <div className="text-xs text-muted-foreground">
        {!asking && "Darkpanel asks for your own sign-in code first, not the registry's."}
        {/* There before it has a text: a live region that comes with one is not reliably read out. */}
        <span role="status" className="text-sm wrap-anywhere text-foreground">
          {asking && `Asking ${registryName(registry)}, up to ${askSeconds(registry)} s`}
        </span>
      </div>
    </>
  )
}

const ID = "registry-sign-in"

interface RegistryFormProps {
  hostId: string
  target: SignInTarget
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: Review) => void
}

// RegistryForm signs the host in to a registry, or replaces its sign-in there. Its plan asks
// the registry, so a wrong password shows beside the field before anything is stored.
export function RegistryForm({ hostId, target, hidden, onCancel, onReview }: RegistryFormProps) {
  const { replace } = target
  const [draft, setDraft] = useState<SignInDraft>({ registry: target.registry, user: target.user, password: "" })
  const [submitted, setSubmitted] = useState(false)
  const { asking } = useStepUp()
  const { registry = "", problem } = normalizeRegistry(draft.registry)
  const user = draft.user.trim()
  const plan = useFormPlan({
    action: SIGN_IN,
    hostId,
    // What is wrong with a registry that stands fixed belongs to no field.
    fields: replace ? ["user", "password"] : ["registry", "user", "password"],
    onPlanned: (made) => {
      const name = registryName(registry)
      // Without the password: a review's input becomes a key of the query cache.
      onReview({ action: SIGN_IN, title: `Sign in to ${name}`, input: { registry, user }, plan: made, done: `Signed in to ${name}` })
    },
  })
  const problems: Partial<SignInDraft> = {
    registry: draft.registry.trim() === "" ? "Name the registry" : problem,
    user: user === "" ? "Enter the user" : undefined,
    password: draft.password === "" ? "Enter the password or token" : undefined,
  }
  const shown = submitted ? problems : {}

  // The kit gives the focus to the first field, which an offer has filled in already.
  const filled = target.registry !== "" && !replace
  useEffect(() => {
    if (!filled) return
    const id = window.setTimeout(() => document.getElementById(`${ID}-user`)?.focus())
    return () => window.clearTimeout(id)
  }, [filled])

  return (
    <FormDialog
      {...headOf(target)}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, Object.values(problems).some((p) => p !== undefined) ? null : { registry, user, password: draft.password })
      }}
    >
      <SignInFields
        id={ID}
        draft={draft}
        replace={replace}
        why={target.why}
        errors={{
          registry: shown.registry ?? plan.refused.registry,
          user: shown.user ?? plan.refused.user,
          password: shown.password ?? plan.refused.password,
        }}
        asking={plan.busy && !asking}
        onChange={(part) => {
          setDraft({ ...draft, ...part })
          plan.forget()
        }}
      />
    </FormDialog>
  )
}
