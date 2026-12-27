// How long the errors may take to render: those that an answer brings render in
// a task of React's own, after the code that set them has ended.
const RENDER_MS = 500
const LOOK_MS = 10

// focusFirstInvalid moves focus, once the errors have rendered, to the first
// field a failed submit marked aria-invalid; its error note is tied to it by
// aria-describedby, so a screen reader reads the problem with the field.
export function focusFirstInvalid(form: HTMLElement) {
  const look = (left: number) => {
    // A dialog stands on for a moment while it closes, and the focus would go with it.
    if (!form.isConnected || form.closest("[data-state=closed]") !== null) return
    const field = form.querySelector<HTMLElement>('[aria-invalid="true"]')
    if (field !== null) field.focus()
    else if (left > 0) window.setTimeout(look, LOOK_MS, left - LOOK_MS)
  }
  window.setTimeout(look, 0, RENDER_MS)
}
