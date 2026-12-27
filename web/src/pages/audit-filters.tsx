import { useId, useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { ChevronDown, X } from "lucide-react"
import {
  Combobox, ComboboxClearTrigger, ComboboxContent, ComboboxControl, ComboboxEmpty, ComboboxInput, ComboboxItem, ComboboxItemIndicator, ComboboxItemText, ComboboxList, ComboboxTrigger,
} from "darkraise-ui/components/combobox"
import { Label } from "darkraise-ui/components/label"
import { TOKENS_QUERY_KEY, USERS_QUERY_KEY, listTokens, listUsers } from "@/api/client"
import type { Host } from "@/api/types"
import { Picker } from "@/components/form-dialog"
import { EVENT_TITLES, eventTitle, type AuditFilter } from "@/lib/audited"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"

// The kit's Select has no empty value.
const ALL = "all"

function ActionPicker({ value, onChange }: { value: string; onChange: (action: string) => void }) {
  const id = useId()
  const titles = useQuery({
    queryKey: ["action-titles"],
    queryFn: () => import("@/lib/action-titles").then((m) => m.ACTION_TITLES),
    staleTime: Infinity,
    gcTime: Infinity,
  })
  const label = value === "" ? "" : eventTitle(value, (action) => titles.data?.[action] ?? action)
  // What is typed, null while nobody types: then the field shows the chosen action.
  const [typed, setTyped] = useState<string | null>(null)
  const all = Object.entries({ ...titles.data, ...EVENT_TITLES })
    .map(([action, title]) => ({ value: action, label: title ?? action }))
    .sort((a, b) => a.label.localeCompare(b.label))
  const words = (typed ?? "").toLowerCase().split(" ")
  const items = all.filter((o) => words.every((w) => o.label.toLowerCase().includes(w) || o.value.includes(w)))
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>Action</Label>
      <Combobox
        items={items}
        value={value}
        inputValue={typed ?? label}
        onInputValueChange={(d) => setTyped(d.value)}
        onValueChange={(d) => {
          setTyped(null)
          onChange(d.value[0] ?? "")
        }}
        onOpenChange={(open) => (open ? undefined : setTyped(null))}
        placeholder="All actions"
      >
        <ComboboxControl>
          <ComboboxInput id={id} autoComplete="off" spellCheck={false} />
          {value !== "" && <ComboboxClearTrigger aria-label="Clear the action"><X aria-hidden className="size-4" /></ComboboxClearTrigger>}
          <ComboboxTrigger aria-label="Show the actions"><ChevronDown aria-hidden className="size-4" /></ComboboxTrigger>
        </ComboboxControl>
        <ComboboxContent>
          <ComboboxEmpty>No such action</ComboboxEmpty>
          <ComboboxList>
            {items.map((item) => (
              <ComboboxItem key={item.value} item={item}>
                <ComboboxItemText>{item.label}</ComboboxItemText>
                <ComboboxItemIndicator />
              </ComboboxItem>
            ))}
          </ComboboxList>
        </ComboboxContent>
      </Combobox>
    </div>
  )
}

// AuditFilters narrows the log to a host, to who did it and to an action. Below admin
// nobody may list the users, so a member is offered itself and its own tokens. seen are
// the actors of the entries in sight, who can be deleted since.
export function AuditFilters({ hosts, seen, filter, onFilter }: { hosts: Host[]; seen: string[]; filter: AuditFilter; onFilter: (changed: Partial<AuditFilter>) => void }) {
  const id = useId()
  const { session } = useSession()
  const admin = isAdmin(session)
  const users = useQuery({ queryKey: USERS_QUERY_KEY, queryFn: listUsers, enabled: admin })
  const tokens = useQuery({ queryKey: TOKENS_QUERY_KEY, queryFn: listTokens, enabled: session !== null })
  const people = users.data?.users ?? (session === null ? [] : [session.user])
  const own = hosts.find((h) => h.isLocal)
  const actors: [string, string][] = [
    ...people.map((u): [string, string] => [`user:${u.id}`, u.username]),
    ...(tokens.data?.tokens ?? []).map((t): [string, string] => [`token:${t.id}`, `API token ${t.name}`]),
    ...(own !== undefined ? [[`local:root@${own.id}`, `root on ${own.name}`] as [string, string]] : []),
  ]
  const gone = users.data === undefined ? [] : [...new Set([...seen, filter.user])].filter((a) => a.startsWith("user:") && !actors.some(([v]) => v === a))
  actors.push(...gone.map((a): [string, string] => [a, `Deleted user …${a.slice(-4)}`]))
  const places = hosts.map((h): [string, string] => [h.id, h.name])
  // What the address asks for can be gone.
  const offered = (all: string, choices: [string, string][], chosen: string): [string, string][] => [
    [ALL, all],
    ...choices,
    ...(chosen === "" || choices.some(([v]) => v === chosen) ? [] : [[chosen, chosen] as [string, string]]),
  ]
  const set = (name: "host" | "user") => (v: string) => onFilter({ [name]: v === ALL ? "" : v })
  return (
    <div role="search" aria-label="Audit log" className="grid grid-cols-1 gap-3 sm:grid-cols-3">
      <Picker id={`${id}-host`} label="On host" value={filter.host || ALL} options={offered("All hosts", places, filter.host)} onChange={set("host")} />
      <Picker id={`${id}-user`} label="User" value={filter.user || ALL} options={offered("All users", actors, filter.user)} onChange={set("user")} />
      <ActionPicker value={filter.action} onChange={(action) => onFilter({ action })} />
    </div>
  )
}
