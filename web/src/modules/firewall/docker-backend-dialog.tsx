import { useEffect, useState, type ReactNode } from "react"
import { Link } from "react-router"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { LeavingButton } from "@/components/busy-button"
import { CommandBlock } from "@/components/command-block"
import { StatusPill } from "@/components/visual/status-pill"
import { Can } from "@/session/can"
import { forwardingCommand, isPrepared, RESTART_DOCKER, setBackend, TOO_OLD, type Command } from "./docker-backend"
import type { BackendName, DockerBackend, DockerStatus } from "./types"

export interface DockerBackendDialogProps {
  hostId: string
  docker: DockerStatus
  backend: DockerBackend
  ufwOn: boolean
  target: BackendName | null // the backend the steps lead to; null keeps the dialog closed
  onClose: () => void
  onPrepare: () => void
}

function Step({ text, fine = false, command, children }: { text: ReactNode; fine?: boolean; command?: Command | null; children?: ReactNode }) {
  return (
    <li className="ps-1">
      <div className="flex min-w-0 flex-col gap-2">
        <div className="flex items-start justify-between gap-2">
          <p className="min-w-0 wrap-anywhere">{text}</p>
          {/* There before the step is done: one that comes with its text is not reliably read out. */}
          <div role="status" className="shrink-0">
            {fine && <StatusPill status="ok" label="Fine" />}
          </div>
        </div>
        {command && <CommandBlock {...command} />}
        {children}
      </div>
    </li>
  )
}

function SetBackend({ backend, target }: { backend: DockerBackend; target: BackendName }) {
  const { file, check } = setBackend(backend)
  return (
    <Step
      text={
        <>
          {`Set "firewall-backend" to "${target}" in `}
          <code className="font-mono text-xs">{file}</code>, then check the file.
        </>
      }
      command={check}
    />
  )
}

const restart: Command = { label: "Restart Docker", text: RESTART_DOCKER }

function ToNftables({ backend, onPrepare }: { backend: DockerBackend; onPrepare: () => void }) {
  const forwarding = forwardingCommand(backend.forwarding)
  const prepared = backend.strategy === "nftables" ? backend.table === "loaded" : isPrepared(backend)
  return (
    <>
      <Step text="Turn forwarding on, now and at boot. Docker does not start without it." fine={forwarding === null} command={forwarding} />
      <SetBackend backend={backend} target="nftables" />
      <Step
        text={'Do not restart the host yet: a denied source could reach its port. Wait until this page says "Prepared for nftables", at most 5 minutes.'}
        fine={prepared}
      >
        {!prepared && (
          <Can need="operate">
            <div>
              <LeavingButton size="sm" busy={false} disabled={backend.next !== "nftables"} onClick={onPrepare}>
                Prepare now
              </LeavingButton>
            </div>
          </Can>
        )}
      </Step>
      <Step text="Restart Docker. Containers restart too, unless live-restore is on, and have no connections for up to a minute." command={restart} />
      <Step text={'This page then says "Docker uses nftables".'} fine={backend.strategy === "nftables"} />
    </>
  )
}

function ToIptables({ backend }: { backend: DockerBackend }) {
  return (
    <>
      <SetBackend backend={backend} target="iptables" />
      <Step text="Restart Docker. Containers have no connections for up to a minute." command={restart} />
      <Step text={'This page then says "Docker uses iptables".'} fine={backend.strategy === "iptables"} />
    </>
  )
}

function Against({ hostId, reasons }: { hostId: string; reasons: string[] }) {
  return (
    <Alert variant="warning">
      <AlertDescription className="flex flex-col items-start gap-2">
        <p>Do not switch this host to nftables:</p>
        <ul aria-label="Reasons against nftables" className="list-disc pl-5 wrap-anywhere">
          {reasons.map((reason) => (
            <li key={reason}>{reason}</li>
          ))}
        </ul>
        {reasons.some((reason) => TOO_OLD.test(reason)) && (
          <Link to={`/hosts/${encodeURIComponent(hostId)}/system`} className="font-medium underline underline-offset-4">
            Update Docker
          </Link>
        )}
      </AlertDescription>
    </Alert>
  )
}

function Warning({ text }: { text: string }) {
  return (
    <Alert variant="warning">
      <AlertDescription>{text}</AlertDescription>
    </Alert>
  )
}

function Guide({ hostId, docker, backend, ufwOn, target, onPrepare }: Omit<DockerBackendDialogProps, "target" | "onClose"> & { target: BackendName }) {
  if (target === "nftables" && backend.against !== undefined) return <Against hostId={hostId} reasons={backend.against} />
  const bare = !docker.enabled || !ufwOn
  // Where the integration cannot be turned on, iptables is the way to where it can.
  const wayOut = target === "iptables" && docker.available && !docker.supported
  if (bare && !wayOut) {
    return <Warning text="Turn on UFW and the integration first. Without both, Darkpanel does not protect published ports after the change." />
  }
  return (
    <>
      {bare && <Warning text="Published ports are open to everyone after the change, until UFW and the integration are on." />}
      <ol className="flex list-decimal flex-col gap-4 ps-5 text-sm">{target === "nftables" ? <ToNftables backend={backend} onPrepare={onPrepare} /> : <ToIptables backend={backend} />}</ol>
    </>
  )
}

// DockerBackendDialog tells how Docker is moved to its other firewall backend by hand, or
// why this host should not be moved now.
export function DockerBackendDialog({ target, onClose, ...guide }: DockerBackendDialogProps) {
  // The kit's focus trap picks the first button once the content is there. Kept as state,
  // the title is known only after that, and gets the focus last.
  const [title, setTitle] = useState<HTMLHeadingElement | null>(null)
  useEffect(() => title?.focus(), [title])
  return (
    <Dialog open={target !== null} onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent size="lg">
        <DialogHeader className="pe-7">
          <DialogTitle ref={setTitle} tabIndex={-1}>
            Change Docker&apos;s firewall backend
          </DialogTitle>
          <DialogDescription>Docker calls its nftables backend experimental. Darkpanel does not switch it for you, but keeps your rules in place on both.</DialogDescription>
        </DialogHeader>
        {target !== null && <Guide {...guide} target={target} />}
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Close
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
