import { useId, type Ref } from "react"
import { ChevronDown } from "lucide-react"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { BusyButton } from "@/components/busy-button"
import { Picker } from "@/components/form-dialog"
import { hostText, type AddressedHost } from "./dns"

export interface HostAddressProps {
  button?: Ref<HTMLButtonElement>
  hosts: AddressedHost[]
  // The name of the host that is being asked.
  asking?: string
  // The host that answered last, with its addresses of the record's kind.
  answered?: { host: string; addresses: string[] }
  // Why the host asked last gave no address.
  trouble?: string
  // What the field of the address holds.
  value: string
  onAsk: (host: AddressedHost) => void
  onAddress: (address: string) => void
}

// HostAddress offers the public addresses of the hosts under the field of an address.
export function HostAddress({ button, hosts, asking, answered, trouble, value, onAsk, onAddress }: HostAddressProps) {
  const id = useId()
  return (
    <div className="flex min-w-0 flex-col items-start gap-3">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <BusyButton ref={button} type="button" size="sm" variant="outline" busy={asking !== undefined}>
            {asking === undefined ? "Use a host's address" : `Asking ${asking}`}
            {asking === undefined && <ChevronDown aria-hidden />}
          </BusyButton>
        </DropdownMenuTrigger>
        <DropdownMenuContent
          align="start"
          onCloseAutoFocus={(event) => {
            // A host can answer before the menu has gone, and its address has the focus then.
            if (document.activeElement !== document.body) event.preventDefault()
          }}
        >
          {hosts.map((host) => (
            <DropdownMenuItem key={host.id} disabled={!host.online} onSelect={() => onAsk(host)}>
              {hostText(host)}
            </DropdownMenuItem>
          ))}
        </DropdownMenuContent>
      </DropdownMenu>
      {answered?.addresses.some((a) => a !== value) && (
        <div className="w-full">
          {/* The kit shows a value that is no option as it is, which would name what was typed an address of the host. */}
          <Picker
            id={`${id}-address`}
            label={`Address of ${answered.host}`}
            value={answered.addresses.includes(value) ? value : "Choose an address"}
            options={answered.addresses.map((a) => [a, a])}
            onChange={onAddress}
          />
        </div>
      )}
      {/* Out of the layout while empty, and not hidden: a live region shown together with its text is not reliably read out. */}
      <p role="status" className="text-sm wrap-anywhere text-warning-text empty:absolute">
        {trouble}
      </p>
    </div>
  )
}
