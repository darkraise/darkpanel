const TIME = /^([01]\d|2[0-3]):[0-5]\d$/
const DAY = 24 * 60

const minutes = (time: string) => Number(time.slice(0, 2)) * 60 + Number(time.slice(3))

// windowText says when a daily update window is; both times are empty when off.
export const windowText = (start: string, end: string) => (start === "" ? "Off" : `Daily from ${start} to ${end} on the host's clock`)

// windowErrors says what keeps start and end from being a daily update window,
// by field. An end before the start is on the next day.
export function windowErrors(start: string, end: string): { start?: string; end?: string } {
  const errors: { start?: string; end?: string } = {}
  if (!TIME.test(start)) errors.start = "Use a time such as 02:00"
  if (!TIME.test(end)) errors.end = "Use a time such as 04:00"
  if (errors.start === undefined && errors.end === undefined && (minutes(end) - minutes(start) + DAY) % DAY < 60) errors.end = "The window is at least 1 hour long"
  return errors
}
