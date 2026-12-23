import { Picker, TextField } from "@/components/form-dialog"
import type { HostOption } from "./types"
import { ENDPOINT_KIND, NOWHERE, OTHER, type Reached } from "./wireguard"

export interface EndpointFieldProps {
  id: string
  label: string
  host: Pick<HostOption, "endpoints">
  value: Reached
  // The network's UDP port, where it is known.
  port?: number
  // What is wrong with the address.
  error?: string
  onChange: (reached: Reached) => void
}

// EndpointField asks where the others reach a host: at an address that Darkpanel
// proposes, at another one, or nowhere.
export function EndpointField({ id, label, host, value, port, error, onChange }: EndpointFieldProps) {
  const { choice, typed } = value
  const passedOn = port === undefined ? "its UDP port" : `${port}/udp`
  return (
    <>
      <Picker
        id={id}
        label={label}
        value={choice}
        options={[...host.endpoints.map((e): [string, string] => [e.value, `${e.value}, ${ENDPOINT_KIND[e.kind]}`]), [OTHER, "Another address"], [NOWHERE, "Nowhere: it only connects to others"]]}
        error={choice === OTHER ? undefined : error}
        onChange={(next) => onChange({ choice: next, typed })}
      />
      {host.endpoints.find((e) => e.value === choice)?.kind === "seen" && <p className="text-xs text-muted-foreground">{`Works only if ${passedOn} is passed on to this host.`}</p>}
      {choice === OTHER && (
        <TextField id={`${id}-typed`} label="Address" value={typed} error={error} note="An IP address, with a port when it is not the host's own." onChange={(next) => onChange({ choice, typed: next })} />
      )}
    </>
  )
}
