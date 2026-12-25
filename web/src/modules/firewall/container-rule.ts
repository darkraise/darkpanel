import type { ContainerRule, Rule } from "./types"

// containerRuleOf is the container rule that a rule stands for, whose comment is
// "ctr <id>". Somebody can type the same comment on a manual rule.
export function containerRuleOf(rule: Rule, containers: ContainerRule[]): ContainerRule | undefined {
  return rule.origin === "manual" ? undefined : containers.find((c) => rule.comment === `ctr ${c.id}`)
}

// containerRuleText names a container rule by what it does.
export function containerRuleText({ kind, from, binding: b }: ContainerRule): string {
  const addr = b.hostAddr === undefined ? "" : `${b.hostAddr.includes(":") ? `[${b.hostAddr}]` : b.hostAddr}:`
  return `${kind} ${from ?? "any source"} to ${b.selector} on ${addr}${b.hostPort}/${b.proto}`
}

// removalTitle is of a container rule, which can stand behind several rules of the table:
// all of these go with it.
export function removalTitle(rule: ContainerRule): string {
  return `Remove container rule: ${containerRuleText(rule)}`
}
