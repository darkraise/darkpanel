import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"

// ManualConsent asks about a plan that was refused with
// firewall.manual_required. refused is the server's detail, and null while
// there is nothing to ask. A closed dialog stays mounted until its exit
// animation ends, and darkraise-ui still reports pointer-downs outside it,
// such as the click on Apply in the change dialog that replaced it.
export function ManualConsent({ refused, onCancel, onAgree }: { refused: string | null; onCancel: () => void; onAgree: () => void }) {
  return (
    <Dialog open={refused !== null} onOpenChange={(open) => !open && refused !== null && onCancel()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>This changes more than Darkpanel&apos;s own rules</DialogTitle>
          <DialogDescription className="wrap-anywhere">{refused}</DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button variant="outline" onClick={onCancel}>
            Cancel
          </Button>
          <Button variant="destructive" onClick={onAgree}>
            Change it anyway
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
