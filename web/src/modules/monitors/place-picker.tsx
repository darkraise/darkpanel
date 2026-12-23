import type { Host } from "@/api/types"
import { Picker } from "@/components/form-dialog"
import { whyNot } from "./places"

// How many hosts are named when none can check; the others are only counted.
const NAMED = 5

export interface PlacePickerProps {
  id: string
  hosts: Host[]
  value: string
  error?: string
  note?: string
  onChange: (id: string) => void
}

// PlacePicker chooses the host that checks. One that cannot check says why.
export function PlacePicker({ id, hosts, value, error, note, onChange }: PlacePickerProps) {
  // A monitor can have a host that was revoked since.
  const places = hosts.filter((h) => h.state === "enrolled" || h.id === value)
  const none = places.every((h) => whyNot(h) !== undefined)
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Picker
        id={id}
        label="Checked from"
        value={value}
        options={places.map((h) => [h.id, h.name, whyNot(h)])}
        error={none ? "No host can check now" : error}
        note={note}
        onChange={onChange}
      />
      {none && (
        <ul className="flex flex-col gap-1 text-xs text-muted-foreground">
          {places.slice(0, NAMED).map((h) => (
            <li key={h.id} className="wrap-anywhere">{`${h.name}: ${whyNot(h) ?? ""}`}</li>
          ))}
          {places.length > NAMED && <li>{`and ${places.length - NAMED} more`}</li>}
        </ul>
      )}
    </div>
  )
}
