import { useState } from "react"
import { Link } from "react-router"
import { useQueryClient } from "@tanstack/react-query"
import { Button } from "darkraise-ui/components/button"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { RadioGroup, RadioGroupItem } from "darkraise-ui/components/radio-group"
import { FormDialog } from "@/components/form-frame"
import { ROLLOUTS_QUERY_KEY, changeError, changeInProgress } from "@/api/client"
import type { Channel, Host } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { useReturnFocus } from "@/lib/return-focus"
import { isOlder, useControllerVersion } from "@/lib/versions"

const RELEASES = "https://github.com/Darkraise/darkpanel/releases"

const SEMVER = /^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$/

// Exported beside the dialog because Contracts fix its home; the start-rollout
// form shares it.
// eslint-disable-next-line react-refresh/only-export-components
export function releaseError({ version, channel }: Release): string | undefined {
  if (!SEMVER.test(version)) return "Enter a version such as 1.2.3."
  return channel === "stable" && version.includes("-") ? `${version} is a pre-release: choose Beta.` : undefined
}

export interface Release {
  version: string
  channel: Channel
}

export function ReleaseFields({
  value,
  onChange,
  errors,
}: {
  value: Release
  onChange: (v: Release) => void
  errors: { version?: string }
}) {
  // A value corrected after it was refused is not refused any more.
  const error = errors.version === undefined ? undefined : releaseError(value)
  return (
    <>
      <div className="flex flex-col gap-2">
        <Label htmlFor="release-version">Version</Label>
        <Input
          id="release-version"
          placeholder="1.2.3"
          autoComplete="off"
          autoFocus
          value={value.version}
          onChange={(e) => onChange({ ...value, version: e.target.value })}
          aria-invalid={error !== undefined}
          aria-describedby={error !== undefined ? "release-version-error release-version-hint" : "release-version-hint"}
        />
        {error !== undefined && (
          <p id="release-version-error" className="text-sm text-destructive-text">
            {error}
          </p>
        )}
        <p id="release-version-hint" className="text-xs text-muted-foreground">
          {"The newest versions of both channels are on the "}
          <a href={RELEASES} target="_blank" rel="noreferrer" className="underline underline-offset-4">
            releases page
          </a>
          {". A pre-release is on Beta."}
        </p>
      </div>
      <fieldset className="flex flex-col gap-2">
        <legend className="text-sm font-medium">Channel</legend>
        <RadioGroup value={value.channel} onValueChange={(v) => onChange({ ...value, channel: v as Channel })} aria-label="Channel" className="flex flex-wrap gap-4">
          <div className="flex items-center gap-2">
            <RadioGroupItem id="release-channel-stable" value="stable" />
            <Label htmlFor="release-channel-stable">Stable</Label>
          </div>
          <div className="flex items-center gap-2">
            <RadioGroupItem id="release-channel-beta" value="beta" />
            <Label htmlFor="release-channel-beta">Beta</Label>
          </div>
        </RadioGroup>
      </fieldset>
    </>
  )
}

type Phase = "closed" | "form" | "plan"

const EMPTY: Release = { version: "", channel: "stable" }

export function UpdateNowButton({
  host,
  label = "Update now",
  size,
  quiet,
  disabled,
}: {
  host: Host
  label?: string
  size?: "sm"
  // Not the main thing to do where it stands.
  quiet?: boolean
  disabled?: boolean
}) {
  const client = useQueryClient()
  const [phase, setPhase] = useState<Phase>("closed")
  const [release, setRelease] = useState<Release>(EMPTY)
  const [errors, setErrors] = useState<{ version?: string }>({})
  const [started, setStarted] = useState(false)
  const opener = useReturnFocus(phase !== "closed")
  const own = useControllerVersion()

  // The version that an agent behind its controller most likely needs.
  function open() {
    if (own !== null && host.agentVersion !== null && SEMVER.test(own) && isOlder(host.agentVersion, own)) setRelease({ version: own, channel: own.includes("-") ? "beta" : "stable" })
    setPhase("form")
  }

  if (host.state !== "enrolled") return null

  function reset() {
    setPhase("closed")
    setRelease(EMPTY)
    setErrors({})
  }

  function submit() {
    const version = releaseError(release)
    setErrors({ version })
    if (version !== undefined) {
      document.getElementById("release-version")?.focus()
      return
    }
    setPhase("plan")
  }

  return (
    <>
      <Button ref={opener} size={size} variant={quiet ? "outline" : undefined} disabled={disabled} onClick={open}>
        {label}
      </Button>
      {started && (
        <Link to="/rollouts" className="self-center text-sm font-medium underline underline-offset-4">
          Follow the rollout
        </Link>
      )}
      {(phase === "form" || phase === "plan") && (
        <FormDialog
          title={`Update ${host.name}`}
          description={`${host.agentVersion === null ? "" : `It runs ${host.agentVersion} now. `}The update runs as a rollout of this one host.`}
          hidden={phase !== "form"}
          onCancel={reset}
          onSubmit={submit}
        >
          <ReleaseFields value={release} onChange={setRelease} errors={errors} />
        </FormDialog>
      )}
      <ChangeDialog
        open={phase === "plan"}
        onOpenChange={(next) => (next ? undefined : reset())}
        onBack={() => setPhase("form")}
        title={`Update ${host.name}`}
        target={{ name: "core.update.rollout", version: 1 }}
        input={{ hosts: [host.id], version: release.version, channel: release.channel }}
        onApplied={(change) => {
          if (changeError(change) !== null || changeInProgress(change)) return
          setStarted(true)
          void client.invalidateQueries({ queryKey: ROLLOUTS_QUERY_KEY })
          void client.invalidateQueries({ queryKey: ["update-status", host.id] })
        }}
      />
    </>
  )
}
