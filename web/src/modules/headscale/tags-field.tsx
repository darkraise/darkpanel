import { useState } from "react"
import { CheckField } from "@/components/form-dialog"
import { ReadState } from "@/components/section"
import { usePolicy } from "./headscale"

// useTags holds which of the tags are ticked that the policy of a server names. Only these can
// be given.
export function useTags(hostId: string, first: string[]) {
  const policy = usePolicy(hostId)
  const [ticked, setTicked] = useState(first)
  const known = policy.data?.tags ?? []
  return { policy, known, tags: known.filter((t) => ticked.includes(t)), setTicked }
}

export interface TagsFieldProps {
  id: string
  of: ReturnType<typeof useTags>
  submitted: boolean
  // What the last plan refused.
  refused: Record<string, string>
  onChange: () => void
}

export function TagsField({ id, of: { policy, known, tags, setTicked }, submitted, refused, onChange }: TagsFieldProps) {
  // A refusal of one tag stands at its check box, and that nothing is chosen at the first.
  function errorOf(tag: string): string | undefined {
    if (submitted && tags.length === 0 && tag === known[0]) return "Choose at least one tag."
    const i = tags.indexOf(tag)
    return i === -1 ? undefined : refused[`tags/${i}`]
  }
  return (
    <div role="group" aria-labelledby={id} className="flex min-w-0 flex-col gap-3">
      <span id={id} className="text-sm font-medium">
        Tags
      </span>
      <ReadState what="the tags" read={policy} />
      {policy.data !== undefined && known.length === 0 && <p className="text-sm">The policy names no tag. Add one to its tagOwners first.</p>}
      {known.map((tag) => (
        <CheckField
          key={tag}
          id={`${id}-${tag}`}
          label={tag}
          error={errorOf(tag)}
          checked={tags.includes(tag)}
          onChange={(on) => {
            setTicked((all) => (on ? [...all, tag] : all.filter((t) => t !== tag)))
            onChange()
          }}
        />
      ))}
    </div>
  )
}
