import { useState } from "react"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Label } from "darkraise-ui/components/label"
import { Switch } from "darkraise-ui/components/switch"
import { CheckField, FormDialog, Picker, TextField } from "@/components/form-dialog"
import { useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import { HOST_KEY_PINNED, readDraft, SIGN_IN, STACK_FIELDS, type Stack, type StackDraft, type StackField } from "./stacks"

interface FormProps {
  hostId: string
  stack: Stack
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: Review) => void
}

const TRUST = "stacks.stack.trust"

// TrustForm says what trust gives before the code is asked for.
export function TrustForm({ hostId, stack: { name }, hidden, onCancel, onReview }: FormProps) {
  const plan = useFormPlan({
    action: TRUST,
    hostId,
    fields: [],
    onPlanned: (made, input) => onReview({ action: TRUST, title: `Trust stack ${name}`, input, done: `${name} is trusted with root`, plan: made }),
  })
  return (
    <FormDialog
      title={`Trust stack ${name}`}
      description="A trusted stack skips the policy: its containers can hold root on this host."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => plan.submit(form, { name })}
    >
      <p className="text-sm">Untrust puts the policy back; the next deploy is checked again.</p>
      <p className="text-xs text-muted-foreground">Trust asks for your authenticator code first.</p>
    </FormDialog>
  )
}

const ROTATE = "stacks.stack.rotate-key"

// RotateForm says what a new deploy key does before the code is asked for;
// onRotated shows the key that was made.
export function RotateForm({ hostId, stack: { name, auth }, hidden, onCancel, onReview, onRotated }: FormProps & { onRotated: () => void }) {
  const plan = useFormPlan({
    action: ROTATE,
    hostId,
    fields: [],
    onPlanned: (made, input) => onReview({ action: ROTATE, title: `Rotate the deploy key of ${name}`, input, done: `${name} has a new deploy key`, plan: made, next: onRotated }),
  })
  const used = auth === "key"
  return (
    <FormDialog
      title={`Rotate the deploy key of ${name}`}
      description={used ? "Fetches fail until the Git host accepts the new key." : "A stack needs a deploy key before it moves to an SSH repository."}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => plan.submit(form, { name })}
    >
      <p className="text-sm">{used ? "The new key is shown next. Remove the old one from the Git host." : "Fetches do not use it until Edit sets such a repository."}</p>
      <p className="text-xs text-muted-foreground">Rotate key asks for your authenticator code first.</p>
    </FormDialog>
  )
}

interface StackFieldsProps {
  // Starts the ids of the fields.
  id: string
  draft: StackDraft
  problems: Partial<Record<StackField, string>>
  // What the host refused, by field.
  refused: Record<string, string>
  submitted: boolean
  hostKeyNote: string
  onChange: (change: Partial<StackDraft>) => void
}

// StackFields are the fields that a new stack and an edit share.
export function StackFields({ id, draft, problems, refused, submitted, hostKeyNote, onChange }: StackFieldsProps) {
  const field = (key: StackField) => ({
    id: `${id}-${key}`,
    value: draft[key],
    error: (submitted || draft[key] !== "" ? problems[key] : undefined) ?? refused[key],
    onChange: (value: string) => onChange({ [key]: value }),
  })
  return (
    <>
      <TextField label="Repository" {...field("repository")} />
      <div className="grid gap-3 sm:grid-cols-2">
        <TextField label="Branch" {...field("branch")} />
        <TextField label="Directory (optional)" {...field("subdirectory")} />
      </div>
      <TextField label="Compose files, one a line" rows={2} {...field("composeFiles")} />
      <Picker label="Sign-in" options={Object.entries(SIGN_IN)} {...field("auth")} />
      {draft.auth === "key" && <TextField label="Host key line (optional)" rows={2} note={hostKeyNote} {...field("knownHosts")} />}
      <div className="grid gap-3 sm:grid-cols-2">
        <TextField label="Check every (minutes)" numeric {...field("pollMinutes")} />
        <TextField label="Wait for health (minutes)" numeric {...field("healthWaitMinutes")} />
      </div>
      <div className="flex items-center gap-2">
        <Switch id={`${id}-auto`} checked={draft.autoDeploy} onCheckedChange={(autoDeploy) => onChange({ autoDeploy })} />
        <Label htmlFor={`${id}-auto`}>Deploy new commits automatically</Label>
      </div>
    </>
  )
}

const EDIT = "stacks.stack.edit"

const same = (a: string[], b: string[]) => a.length === b.length && a.every((v, i) => v === b[i])

// clears says what an edit takes away, as the agent's plan does: trust and the
// HTTPS sign-in were given for the repository of before.
function clears(stack: Stack, repository: boolean, source: boolean): [title: string, text: string] | null {
  const policy = "The next deploy is checked by the policy for untrusted stacks."
  const token = repository && stack.auth === "token"
  if (stack.trusted && repository) return ["A new repository clears the stack's trust", token ? `${policy} A stored HTTPS user and token are cleared too.` : policy]
  if (stack.trusted && source) return ["This clears the stack's trust", policy]
  return token ? ["A new repository clears the stored sign-in", "Its HTTPS user and token were given for the repository of before."] : null
}

// EditForm changes a stack's repository and settings; what stays as it was is
// not sent, so the agent keeps it.
export function EditForm({ hostId, stack, hidden, onCancel, onReview }: FormProps) {
  const { name } = stack
  const pinned = stack.hostKey === HOST_KEY_PINNED
  const [draft, setDraft] = useState<StackDraft>({
    repository: stack.repository,
    branch: stack.branch,
    subdirectory: stack.subdirectory,
    composeFiles: stack.composeFiles.join("\n"),
    auth: stack.auth,
    knownHosts: "",
    pollMinutes: String(stack.pollMinutes),
    healthWaitMinutes: String(stack.healthWaitMinutes),
    autoDeploy: stack.autoDeploy,
  })
  const [submitted, setSubmitted] = useState(false)
  const plan = useFormPlan({
    action: EDIT,
    hostId,
    fields: STACK_FIELDS,
    onPlanned: (made, input) => onReview({ action: EDIT, title: `Edit stack ${name}`, input, done: `${name} saved`, plan: made }),
  })

  const { values, problems } = readDraft(draft)
  const { repository, branch, subdirectory, composeFiles, knownHosts, pollMinutes, healthWaitMinutes } = values
  const ssh = draft.auth === "key"
  const newRepository = repository !== stack.repository
  const newFiles = !same(composeFiles, stack.composeFiles)
  const cleared = clears(stack, newRepository, branch !== stack.branch || subdirectory !== stack.subdirectory || newFiles)

  function input(): Record<string, unknown> {
    return {
      name,
      ...(newRepository && { repository }),
      ...(branch !== stack.branch && { branch }),
      ...(subdirectory !== stack.subdirectory && { subdirectory }),
      ...(newFiles && { composeFiles }),
      ...(draft.auth !== stack.auth && { auth: draft.auth }),
      ...(ssh && knownHosts !== "" && { knownHosts }),
      // Only an SSH repository may keep a pinned key.
      ...(!ssh && pinned && { knownHosts: "" }),
      ...(pollMinutes !== stack.pollMinutes && { pollMinutes }),
      ...(healthWaitMinutes !== stack.healthWaitMinutes && { healthWaitMinutes }),
      ...(draft.autoDeploy !== stack.autoDeploy && { autoDeploy: draft.autoDeploy }),
    }
  }

  return (
    <FormDialog
      title={`Edit stack ${name}`}
      description="The next fetch and deploy use the new values."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, Object.keys(problems).length > 0 ? null : input())
      }}
    >
      <StackFields
        id="stack-edit"
        draft={draft}
        problems={problems}
        refused={plan.refused}
        submitted={submitted}
        hostKeyNote={pinned ? "A line is stored and stays unless you paste another." : "Left empty, the first fetch trusts the key the server shows."}
        onChange={(change) => {
          setDraft((d) => ({ ...d, ...change }))
          plan.forget()
        }}
      />
      {cleared !== null && (
        <Alert variant="warning">
          <AlertTitle as="h3">{cleared[0]}</AlertTitle>
          <AlertDescription>{cleared[1]}</AlertDescription>
        </Alert>
      )}
    </FormDialog>
  )
}

// DeleteForm asks what goes with a stack; ChangeDialog then asks for its name.
export function DeleteForm({ stack: { name }, hidden, onCancel, onReview }: Omit<FormProps, "hostId">) {
  const [containers, setContainers] = useState(true)
  const [wantsVolumes, setVolumes] = useState(false)
  const [wantsData, setData] = useState(false)
  // The agent deletes data only together with the containers that use it.
  const deleteVolumes = containers && wantsVolumes
  const deleteData = containers && wantsData
  const lost = [deleteVolumes && "volumes", deleteData && "data"].filter((l) => l !== false).join(" and the ")
  return (
    <FormDialog
      title={`Delete stack ${name}`}
      description="Its record, deploy key and stored secrets are removed for good."
      hidden={hidden}
      onCancel={onCancel}
      onSubmit={() =>
        onReview({
          action: "stacks.stack.delete",
          title: `Delete stack ${name}`,
          input: { name, ...(!containers && { removeContainers: false }), ...(deleteVolumes && { deleteVolumes }), ...(deleteData && { deleteData }) },
          done: `${name} deleted`,
          note: lost === "" ? undefined : `Deleting the ${lost} cannot be undone. The plan shows when each was last backed up.`,
        })
      }
    >
      <CheckField
        id="stack-delete-containers"
        label="Stop and remove the containers"
        note={`Left off, they keep running and the name ${name} stays taken.`}
        checked={containers}
        onChange={setContainers}
      />
      <CheckField
        id="stack-delete-volumes"
        label="Also delete the volumes"
        note={containers ? "Everything in its named volumes is lost. The review lists unnamed ones, which stay." : "Volumes are deleted only with the containers."}
        checked={deleteVolumes}
        disabled={!containers}
        onChange={setVolumes}
      />
      <CheckField
        id="stack-delete-data"
        label="Also delete the stack's data"
        note={containers ? "Left off, its data directory and what containers wrote in its checkout stay on the host." : "Data is deleted only with the containers."}
        checked={deleteData}
        disabled={!containers}
        onChange={setData}
      />
      {lost !== "" && (
        <Alert variant="destructive">
          <AlertTitle as="h3">{`Deleting the ${lost} cannot be undone`}</AlertTitle>
          <AlertDescription>The review shows when each was last backed up.</AlertDescription>
        </Alert>
      )}
    </FormDialog>
  )
}
