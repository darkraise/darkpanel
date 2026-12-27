import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { toast } from "darkraise-ui/components/sonner"
import { errorMessage } from "@/api/client"
import { BusyButton } from "@/components/busy-button"
import { CopyField } from "@/components/secret-clipboard"
import { Loading, ReadState } from "@/components/section"
import { gitHost, stackQuery, unfetched, type Stack } from "./stacks"
import { useFirstFetch, type FirstFetch } from "./use-first-fetch"

// DeployKey shows a stack's public key and how its Git host's key is trusted.
function DeployKey({ hostId, name }: { hostId: string; name: string }) {
  const detail = useQuery(stackQuery(hostId, name))
  if (!detail.isSuccess) return <ReadState what="the deploy key" read={detail} />
  // What was read before may be the key that a rotation replaced.
  if (!detail.isFetchedAfterMount) return <Loading label="Loading the deploy key" />
  const { publicKey = "", hostKey } = detail.data
  return (
    <>
      <CopyField id="stack-new-key" label="Deploy key" value={publicKey} />
      {hostKey !== undefined && <p className="text-sm">{hostKey}</p>}
    </>
  )
}

export interface AccessDialogProps {
  hostId: string
  stack: Pick<Stack, "name" | "repository" | "branch" | "auth">
  title: string
  description: string
  first: FirstFetch
  // Leads back to the user and token, when the stack signs in with them.
  onBack?: () => void
  // Leads to the form of the stack, offered once its repository could not be read.
  onEdit?: () => void
  onClose: () => void
}

// AccessDialog waits until a stack's repository was read once: with a deploy
// key it shows the key to add, and each try is the operator's (UX-7).
export function AccessDialog({ hostId, stack, title, description, first, onBack, onEdit, onClose }: AccessDialogProps) {
  const byKey = stack.auth === "key"
  const { fetch, start } = first
  const busy = fetch.isPending
  let failure: [title: string, text: string] | undefined
  if (fetch.isError) failure = [`Couldn't fetch ${stack.name}`, errorMessage(fetch.error)]
  else if (fetch.data !== undefined && fetch.data.result !== "ok") failure = unfetched(stack, fetch.data.result)
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <div className="flex min-w-0 flex-col gap-4">
          {byKey && <DeployKey hostId={hostId} name={stack.name} />}
          {/* There before its text: a live region shown together with it is not reliably read out. */}
          <div role="status" aria-label="Fetch progress" aria-live="polite" className="text-sm wrap-anywhere empty:absolute">
            {busy && (
              <>
                <p>{`Reading branch ${stack.branch} from ${gitHost(stack.repository)}.`}</p>
                <p className="text-muted-foreground">A large repository can take a few minutes.</p>
              </>
            )}
          </div>
          {failure !== undefined && (
            <Alert variant="destructive" role="alert">
              <AlertTitle as="h3">{failure[0]}</AlertTitle>
              <AlertDescription className="wrap-anywhere">{failure[1]}</AlertDescription>
            </Alert>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onBack ?? onClose}>
            {onBack === undefined ? "Later" : "Back"}
          </Button>
          {failure !== undefined && onEdit !== undefined && (
            <Button variant="outline" onClick={onEdit}>
              Edit repository
            </Button>
          )}
          <BusyButton autoFocus={!byKey} busy={busy} onClick={start}>
            {busy ? "Fetching" : fetch.isIdle ? "Check now" : "Try again"}
          </BusyButton>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// RotatedKey shows the key a rotation made, and lets a stack that signs in with
// it try the new key.
export function RotatedKey({ hostId, stack, onClose }: { hostId: string; stack: Stack; onClose: () => void }) {
  const { name, auth } = stack
  const first = useFirstFetch(hostId, name, () => {
    toast.success(`${name} fetched with the new key`)
    onClose()
  })
  if (auth === "key") {
    return <AccessDialog hostId={hostId} stack={stack} title="Add this deploy key to the Git host" description="Fetches fail until the repository accepts the new key." first={first} onClose={onClose} />
  }
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Add this deploy key to the new repository</DialogTitle>
          <DialogDescription>{`Then set the repository and the sign-in of ${name} with Edit.`}</DialogDescription>
        </DialogHeader>
        <div className="flex min-w-0 flex-col gap-4">
          <DeployKey hostId={hostId} name={name} />
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Close
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
