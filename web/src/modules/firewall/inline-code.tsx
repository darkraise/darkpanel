// InlineCode is a text in which what stands between backquotes is code.
export function InlineCode({ text }: { text: string }) {
  return text.split("`").map((part, i) => (i % 2 === 0 ? part : <code key={i} className="font-mono text-xs">{part}</code>))
}
