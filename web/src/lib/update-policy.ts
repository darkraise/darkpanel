import type { Host } from "@/api/types"

export const DAYS: [id: string, label: string][] = [
  ["mon", "Monday"],
  ["tue", "Tuesday"],
  ["wed", "Wednesday"],
  ["thu", "Thursday"],
  ["fri", "Friday"],
  ["sat", "Saturday"],
  ["sun", "Sunday"],
]

// policyText says when the agent of host updates by itself, and nothing where the
// controller does not say it.
export function policyText({ updatePolicy }: Host): string | null {
  if (updatePolicy == null) return null
  const { channel, schedule } = updatePolicy
  if (schedule === null) return `Updates on demand, ${channel}`
  const days = DAYS.filter(([id]) => schedule.days.includes(id)).map(([, label]) => label.slice(0, 3))
  return `Updates ${days.length === DAYS.length ? "daily" : days.join(", ")} from ${schedule.time} UTC, ${channel}`
}
