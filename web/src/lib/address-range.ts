// addressRange writes a single address, as people type it, as the range that the
// actions ask for. Anything else stays as it is, for the host to refuse.
export function addressRange(text: string): string {
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(text)) return `${text}/32`
  return /^[0-9a-f:]*:[0-9a-f:.]*$/i.test(text) ? `${text}/128` : text
}
