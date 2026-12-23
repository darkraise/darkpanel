import type { Host } from "@/api/types"

// whyNot says why a host cannot check monitors. One that is offline can: it checks
// once it is back.
export function whyNot({ state, agentVersion, modules }: Host): string | undefined {
  if (state !== "enrolled") return "it was revoked"
  const module = modules.find((m) => m.id === "monitors")
  if (module === undefined) return agentVersion === null ? "it has not connected yet" : "its agent does not know monitors; update it"
  return module.enabled ? undefined : "the monitors module is off"
}

// firstPlace is the host that checks unless another is chosen: the controller's
// own, or else the first that can. It is empty when none can.
export function firstPlace(hosts: Host[]): string {
  const able = hosts.filter((h) => whyNot(h) === undefined)
  return (able.find((h) => h.isLocal) ?? able[0])?.id ?? ""
}

export const hostNamed = (hosts: Host[], id: string) => hosts.find((h) => h.id === id)?.name ?? "the host"

// listed joins names as a sentence does, and only counts those after the third.
export function listed(names: string[]): string {
  const shown = names.length > 4 ? [...names.slice(0, 3), `${names.length - 3} more`] : names
  return shown.length < 2 ? shown.join("") : `${shown.slice(0, -1).join(", ")} and ${shown[shown.length - 1]!}`
}
