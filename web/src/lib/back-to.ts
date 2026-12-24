// backTo is the way back from a change to the form that asked for it, or none where
// no form did, such as for a removal.
export function backTo<T>(form: T | undefined, open: (form: T) => void): (() => void) | undefined {
  return form === undefined ? undefined : () => open(form)
}
