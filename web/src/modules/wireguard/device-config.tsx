import { useState } from "react"
import { AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "darkraise-ui/components/alert-dialog"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { CommandBlock } from "@/components/command-block"
import { QrCode } from "@/components/qr-code"
import { downloadText } from "@/lib/download"
import { useLeaveQuestion } from "@/lib/leave-question"

// NewDevice is what the change that added a device answered. It holds the private key
// of the device, so whoever has it keeps it in its own state only.
export interface NewDevice {
  name: string
  // Whether the device made its key itself: the configuration then holds a text in place
  // of the private key, which the apps refuse.
  ownKey: boolean
  // null when the answer came without it.
  config: string | null
}

function said({ ownKey, config }: NewDevice): string {
  if (config === null) return "The device was added, but its configuration did not arrive. Remove it and add it again."
  return ownKey ? "Enter this on the device. It is not shown again." : "Scan or copy it now. It is not shown again."
}

export interface DeviceConfigProps {
  network: string
  device: NewDevice
  onRemove: () => void
  onClose: () => void
}

// DeviceConfig shows the configuration of a new device the one time that it is there.
// Every way of closing it but Done asks first, and so does leaving the page.
export function DeviceConfig({ network, device, onRemove, onClose }: DeviceConfigProps) {
  const { name, ownKey, config } = device
  const [asking, setAsking] = useState(false)
  useLeaveQuestion(config !== null, () => setAsking(true))
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (open) return
        if (config === null) onClose()
        else setAsking(true)
      }}
    >
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle className="wrap-anywhere">{`Configuration of ${name}`}</DialogTitle>
          <DialogDescription>{said(device)}</DialogDescription>
        </DialogHeader>
        {config !== null && (
          <div className="flex min-w-0 flex-col gap-4">
            {!ownKey && <QrCode value={config} label={`QR code of the configuration of ${name}`} level="L" className="aspect-square w-full max-w-80" />}
            <CommandBlock label="Configuration" text={config} />
          </div>
        )}
        <DialogFooter>
          {config === null ? (
            <Button onClick={onRemove}>Remove</Button>
          ) : (
            <>
              {/* The apps name the tunnel after the file. */}
              {!ownKey && (
                <Button variant="outline" onClick={() => downloadText(`${network}.conf`, config)}>
                  {`Download ${network}.conf`}
                </Button>
              )}
              <Button onClick={onClose}>Done</Button>
            </>
          )}
        </DialogFooter>
        <AlertDialog open={asking} onOpenChange={setAsking}>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>Close without saving?</AlertDialogTitle>
              <AlertDialogDescription>It cannot be shown again.</AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>Keep open</AlertDialogCancel>
              <Button onClick={onClose}>Close</Button>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </DialogContent>
    </Dialog>
  )
}
