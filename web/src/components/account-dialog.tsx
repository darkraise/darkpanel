import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"
import { CommandBlock } from "./command-block"

// AccountDialog says how the user's own password and authenticator code are changed: by root
// on the controller's host, never in the page.
export default function AccountDialog({ onClose }: { onClose: () => void }) {
  const { session } = useSession()
  const username = session?.user.username ?? "<name>"
  return (
    <Dialog open onOpenChange={(next) => (next ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Password and code</DialogTitle>
          <DialogDescription>
            {isAdmin(session) ? "Change them on the server that runs Darkpanel, as root." : "Ask an admin: they are changed on the server that runs Darkpanel, as root."}
          </DialogDescription>
        </DialogHeader>
        <div className="flex min-w-0 flex-col gap-4">
          <CommandBlock label="Set a new password" text={`sudo darkpanel user reset-password --username ${username}`} />
          <CommandBlock label="Set up a new authenticator" text={`sudo darkpanel user reset-totp --username ${username}`} />
          <p className="text-sm text-muted-foreground">Each one signs you out everywhere. A new password also revokes your API tokens.</p>
        </div>
        <DialogFooter>
          <Button onClick={onClose}>Close</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
