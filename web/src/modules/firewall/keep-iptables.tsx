import { useId } from "react"
import { CheckField } from "@/components/form-dialog"

// KeepIptables asks whether Darkpanel names iptables in Docker's settings, so that no
// update of Docker switches the host to another backend.
export function KeepIptables({ checked, disabled, onChange }: { checked: boolean; disabled?: boolean; onChange: (keep: boolean) => void }) {
  return (
    <CheckField
      id={useId()}
      label="Keep Docker on iptables"
      note="Writes one line to /etc/docker/daemon.json. Docker keeps running."
      checked={checked}
      disabled={disabled}
      onChange={onChange}
    />
  )
}
