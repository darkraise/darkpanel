import { useEffect, useState, type ReactNode } from "react"
import { Link } from "react-router"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { LeavingButton } from "@/components/busy-button"
import { CommandBlock } from "@/components/command-block"
import { StatusPill } from "@/components/visual/status-pill"
import { Can } from "@/session/can"
import { InlineCode } from "./inline-code"
import { callOff, forwardingCommand, forwardingDone, forwardingOffIn, isPrepared, RESTART_DOCKER, setBackend, TOO_OLD, type Command } from "./docker-backend"
import type { BackendName, DockerBackend, DockerStatus } from "./types"

export const GUIDE_TITLE = "Change Docker's firewall backend"
export const GUIDE_DESCRIPTION = "Docker calls its nftables backend experimental. Darkpanel does not switch it for you, but keeps your rules in place on both."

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
  const text =
    file === null
      ? `Docker is told to read no file. Set the option \`--firewall-backend=${target}\` in the unit or drop-in that starts it.`
      : `Set "firewall-backend" to "${target}" in \`${file}\`, then check the file.`
  return (
    <Step text={<InlineCode text={text} />} command={check}>
      {backend.alsoIn !== undefined && (
        <p className="wrap-anywhere">
          <InlineCode text={`Take it out of \`${backend.alsoIn}\`: Docker does not start with both. Then run \`sudo systemctl daemon-reload\`.`} />
        </p>
      )}
    </Step>
  )
}

const restart: Command = { label: "Restart Docker", text: RESTART_DOCKER }

function ToNftables({ docker, backend, onPrepare }: { docker: DockerStatus; backend: DockerBackend; onPrepare: () => void }) {
  const prepared = backend.strategy === "nftables" ? backend.table === "loaded" : isPrepared(backend)
  const moved = docker.available && backend.strategy === "nftables"
  const done = moved && (backend.published === "darkpanel" || backend.published === "past")
  return (
    <>
      <Step text="Turn forwarding on, now and at boot. Docker does not start without it." fine={forwardingDone(backend.forwarding)} command={forwardingCommand(backend.forwarding)}>
        {forwardingOffIn(backend.forwarding).map((file) => (
          <p key={file} className="wrap-anywhere">
            <InlineCode text={`\`${file}\` turns it off again at boot. Change it there.`} />
          </p>
        ))}
      </Step>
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
      <Step text={'This page then says "Docker uses nftables".'} fine={done}>
        {moved && !done && <p>Darkpanel is changing its rules. After a minute, look at the card behind this guide.</p>}
      </Step>
    </>
  )
}

function ToIptables({ docker, backend, ufwOn }: { docker: DockerStatus; backend: DockerBackend; ufwOn: boolean }) {
  const moved = docker.available && backend.strategy === "iptables"
  // The table goes when Darkpanel's rules for iptables are in place. With UFW off it stays.
  const done = moved && (!ufwOn || backend.table === undefined)
  return (
    <>
      <SetBackend backend={backend} target="iptables" />
      <Step text="Restart Docker. Containers have no connections for up to a minute." command={restart} />
      <Step text={'This page then says "Docker uses iptables".'} fine={done}>
        {moved && !done && <p>Darkpanel is changing its rules. After a minute, look at the card behind this guide.</p>}
      </Step>
    </>
  )
}

const STEPS = "flex list-decimal flex-col gap-4 ps-5 text-sm"

// WayBack is for somebody who has begun the steps to nftables: how to call the move off
// before Docker restarts, and what to do when it does not start.
function WayBack({ docker, backend, ufwOn }: { docker: DockerStatus; backend: DockerBackend; ufwOn: boolean }) {
  if (!docker.available) {
    return (
      <section aria-label="When Docker does not start" className="flex flex-col gap-4 text-sm">
        <p>Docker does not answer. If that does not end, read why, or go back to iptables:</p>
        <CommandBlock label="Read why" text="sudo journalctl -u docker -n 20 --no-pager" />
        <ol className={STEPS}>
          <ToIptables docker={docker} backend={backend} ufwOn={ufwOn} />
        </ol>
      </section>
    )
  }
  if (backend.strategy === "nftables" || backend.next !== "nftables") return null
  return (
    <section aria-label="Stay on iptables" className="flex flex-col gap-2 text-sm">
      <p className="wrap-anywhere">
        <InlineCode text={callOff(backend)} />
      </p>
      <CommandBlock {...setBackend(backend).check} />
    </section>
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

// Guide is what the dialog holds above its button.
export function Guide(props: Omit<DockerBackendDialogProps, "target" | "onClose"> & { target: BackendName }) {
  return (
    <>
      <Way {...props} />
      {props.target === "nftables" && <WayBack {...props} />}
    </>
  )
}

function Way({ hostId, docker, backend, ufwOn, target, onPrepare }: Parameters<typeof Guide>[0]) {
  if (target === "nftables" && backend.against !== undefined) return <Against hostId={hostId} reasons={backend.against} />
  const bare = !docker.enabled || !ufwOn
  // Where the integration cannot be turned on, or Docker does not start, iptables is the
  // way to where they can.
  const wayOut = target === "iptables" && !(docker.available && docker.supported)
  if (bare && !wayOut) {
    return <Warning text="Turn on UFW and the integration first. Without both, Darkpanel does not protect published ports after the change." />
  }
  return (
    <>
      {bare && <Warning text="Published ports are open to everyone after the change, until UFW and the integration are on." />}
      <ol className={STEPS}>
        {target === "nftables" ? <ToNftables docker={docker} backend={backend} onPrepare={onPrepare} /> : <ToIptables docker={docker} backend={backend} ufwOn={ufwOn} />}
      </ol>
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
            {GUIDE_TITLE}
          </DialogTitle>
          <DialogDescription>{GUIDE_DESCRIPTION}</DialogDescription>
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
