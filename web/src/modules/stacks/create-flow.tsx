import { useState } from "react"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { toast } from "darkraise-ui/components/sonner"
import { FormDialog, TextField } from "@/components/form-dialog"
import { useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import { AccessDialog } from "./access-dialog"
import { StackFields } from "./forms"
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
      {/* The controller reads a public repository by itself, and an automatic deploy waits for no secret. */}
      {draft.autoDeploy && auth === "none" && (
        <Alert variant="warning">
          <AlertTitle as="h3">The first deploy will not wait for secrets</AlertTitle>
          <AlertDescription>
            <p>A public repository is fetched and deployed soon after you add it.</p>
            <p>If the stack needs env values, turn this on with Edit after the first deploy.</p>
          </AlertDescription>
        </Alert>
      )}
    </FormDialog>
  )
}

// FinishStack leads from a stack that was made to its first deploy: its
// secrets, then the first fetch, which finds the commit. The secrets come
// first, since an automatic deploy starts as soon as a fetch succeeds.
function FinishStack({ hostId, stack, hidden, onClose, onReview, onFetched }: StepProps & { stack: NewStack; onFetched: (stack: NewStack & { head: string }) => void }) {
  const { name, auth } = stack
  const [step, setStep] = useState<"secrets" | "fetch">("secrets")
  const first = useFirstFetch(hostId, name, (head) => onFetched({ ...stack, head }))

  function leave() {
    toast(`${name} added`, { description: "Open it to finish its key, secrets and first deploy." })
    onClose()
  }

  function back() {
    // A fetch that still runs must not lead on from the form.
    first.fetch.reset()
    setStep("secrets")
  }

  if (step === "secrets") {
    const next = () => {
      setStep("fetch")
      // A deploy key has to be added to the Git host first.
      if (auth !== "key") first.start()
    }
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
  return <FinishStack {...step} stack={stack} onFetched={onFetched} />
}
