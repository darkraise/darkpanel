import { useState } from "react"
import { usePolicy } from "./headscale"

// useTags holds which of the tags are ticked that the policy of a server names. Only these can
// be given.
export function useTags(hostId: string, first: string[]) {
  const policy = usePolicy(hostId)
  const [ticked, setTicked] = useState(first)
  const known = policy.data?.tags ?? []
  return { policy, known, tags: known.filter((t) => ticked.includes(t)), setTicked }
}
