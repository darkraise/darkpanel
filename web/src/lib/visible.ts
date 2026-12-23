const HIDDEN = /[^\p{L}\p{M}\p{N}\p{P}\p{S} ]/gu
const escaped = (char: string) => {
  const code = char.codePointAt(0)!.toString(16)
  return code.length > 4 ? `\\u{${code}}` : `\\u${code.padStart(4, "0")}`
}

// visible writes the characters that a reader does not see, or that turn the direction
// of a text, as \u202e. Whoever may edit a domain can put them into its records.
export const visible = (text: string) => text.replace(HIDDEN, escaped)

// hiddenIn lists these characters of text, each once.
export const hiddenIn = (text: string) => [...new Set(text.match(HIDDEN) ?? [])].map(escaped)
