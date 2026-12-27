import { useRef, useState } from "react"
import { toast } from "darkraise-ui/components/sonner"
import { FormDialog, TextField } from "@/components/form-dialog"
import { useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import { AccessDialog } from "./access-dialog"
import { EditForm, StackFields } from "./forms"
import { SecretsForm } from "./secrets-form"
import { isSSH, nameProblem, readDraft, STACK_FIELDS, type Auth, type Stack, type StackDraft } from "./stacks"
import { useFirstFetch } from "./use-first-fetch"

// NewStack is what the flow keeps of the stack it made.
type NewStack = Pick<Stack, "name" | "repository" | "branch" | "auth" | "healthWaitMinutes">

interface StepProps {
  hostId: string
  // Hidden while its change is reviewed.
  hidden: boolean
  onClose: () => void
  onReview: (review: Review) => void
}

const CREATE = "stacks.stack.create"

function RepositoryForm({ hostId, hostName, stacks, hidden, onClose, onReview, onMade }: StepProps & { hostName: string; stacks: Stack[]; onMade: (stack: NewStack) => void }) {
  const [name, setName] = useState("")
  const [draft, setDraft] = useState<StackDraft>({ repository: "", branch: "main", subdirectory: "", composeFiles: "compose.yaml", auth: "none", knownHosts: "", pollMinutes: "15", healthWaitMinutes: "3", autoDeploy: false })
  const [submitted, setSubmitted] = useState(false)
  const { values, problems } = readDraft(draft)
  const { repository, branch, subdirectory, composeFiles, knownHosts, pollMinutes, healthWaitMinutes } = values
  const auth = draft.auth as Auth
  const plan = useFormPlan({
    action: CREATE,
    hostId,
    fields: ["name", ...STACK_FIELDS],
    onPlanned: (made, input) =>
      onReview({
        action: CREATE,
        title: `Add stack ${name}`,
        input,
        done: `${name} added`,
        plan: made,
        next: () => onMade({ name, repository, branch, auth, healthWaitMinutes: Number(draft.healthWaitMinutes) }),
      }),
  })
  const nameWrong = nameProblem(name, stacks)

  function set(change: Partial<StackDraft>) {
    const next = { ...draft, ...change }
    // A deploy key reads SSH repositories only, and they take nothing else.
    if (change.repository !== undefined && isSSH(change.repository.trim()) !== (next.auth === "key")) next.auth = next.auth === "key" ? "none" : "key"
    setDraft(next)
    plan.forget()
  }

  return (
    <FormDialog
      title={`Add a stack on ${hostName}`}
      description="Step 1 of 3: the repository. Next: its secrets, then the first deploy."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onClose}
      onSubmit={(form) => {
        setSubmitted(true)
        const sound = nameWrong === undefined && Object.keys(problems).length === 0
        plan.submit(
          form,
          sound
            ? { name, repository, branch, ...(subdirectory !== "" && { subdirectory }), composeFiles, auth, ...(auth === "key" && knownHosts !== "" && { knownHosts }), pollMinutes, healthWaitMinutes, ...(draft.autoDeploy && { autoDeploy: true }) }
            : null,
        )
      }}
    >
      <TextField
        id="stack-new-name"
        label="Name"
        value={name}
        error={(submitted || name !== "" ? nameWrong : undefined) ?? plan.refused.name}
        onChange={(v) => {
          setName(v)
          plan.forget()
        }}
      />
      <StackFields id="stack-new" draft={draft} problems={problems} refused={plan.refused} submitted={submitted} hostKeyNote="Left empty, the first fetch trusts the key the server shows." onChange={set} />
    </FormDialog>
  )
}

// FinishStack leads from a stack that was made to its first deploy: its
// secrets, which the first fetch may need, then that fetch, which finds the
// commit.
function FinishStack({ hostId, stack: made, stacks, hidden, onClose, onReview, onFetched }: StepProps & { stack: NewStack; stacks: Stack[]; onFetched: (stack: NewStack & { head: string }) => void }) {
  const [stack, setStack] = useState(made)
  const { name, auth } = stack
  const [step, setStep] = useState<"secrets" | "fetch" | "edit">("secrets")
  // The fetch after an edit is begun before the page is drawn with what that changed.
  const latest = useRef(made)
  const first = useFirstFetch(hostId, name, (head) => onFetched({ ...latest.current, head }))
  const listed = stacks.find((s) => s.name === name)

  function leave() {
    toast.success(`${name} added`, { description: "Open it to finish its key, secrets and first deploy." })
    onClose()
  }

  function back() {
    // A fetch that still runs must not lead on from the form.
    first.fetch.reset()
    setStep("secrets")
  }

  function read(by: Auth) {
    setStep("fetch")
    // A deploy key has to be added to the Git host first.
    if (by !== "key") first.start()
  }

  function edited(input: Partial<NewStack>) {
    latest.current = { ...stack, ...input }
    setStack(latest.current)
    // A new repository or sign-in has no user and token yet.
    if (latest.current.auth === "token" && (input.repository ?? input.auth) !== undefined) setStep("secrets")
    else read(latest.current.auth)
  }

  if (step === "edit" && listed !== undefined) {
    return (
      <EditForm
        hostId={hostId}
        stack={listed}
        hidden={hidden}
        onCancel={() => setStep("fetch")}
        onReview={(review) => onReview({ ...review, next: () => edited(review.input) })}
      />
    )
  }
  if (step === "secrets") {
    const next = () => read(auth)
    return <SecretsForm hostId={hostId} stack={stack} onNext={next} hidden={hidden} onCancel={leave} onReview={onReview} />
  }
  return (
    <AccessDialog
      hostId={hostId}
      stack={stack}
      title={auth === "key" ? "Add this deploy key to the Git host" : `First fetch of ${name}`}
      description={auth === "key" ? "Step 3 of 3. The first fetch works once the repository accepts this key." : "Step 3 of 3. The first deploy needs the newest commit of the branch."}
      first={first}
      onBack={auth === "token" ? back : undefined}
      onEdit={
        listed === undefined
          ? undefined
          : () => {
              first.fetch.reset()
              setStep("edit")
            }
      }
      onClose={leave}
    />
  )
}

export interface CreateFlowProps extends StepProps {
  hostName: string
  stacks: Stack[]
  // Given the new stack once its branch was read: its first deploy is next.
  onFetched: (stack: NewStack & { head: string }) => void
}

// CreateFlow adds a stack (UX-7): each step but the fetch is a change of its
// own, and a stack left half way is finished from its sheet.
export function CreateFlow({ hostName, stacks, onFetched, ...step }: CreateFlowProps) {
  const [stack, setStack] = useState<NewStack | null>(null)
  if (stack === null) return <RepositoryForm {...step} hostName={hostName} stacks={stacks} onMade={setStack} />
  return <FinishStack {...step} stack={stack} stacks={stacks} onFetched={onFetched} />
}
