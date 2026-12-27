import { afterEach, expect, test, vi } from "vitest"
import { focusFirstInvalid } from "./focus-invalid"

function form(): HTMLFormElement {
  document.body.innerHTML = "<form><input id=a><input id=b><input id=c></form>"
  return document.querySelector("form")!
}

const refuse = (...ids: string[]) => ids.forEach((id) => document.getElementById(id)!.setAttribute("aria-invalid", "true"))

afterEach(() => void vi.useRealTimers())

test("the first field in error takes the focus, also when its error renders later", () => {
  vi.useFakeTimers()
  focusFirstInvalid(form())
  vi.advanceTimersByTime(100)
  expect(document.activeElement).toBe(document.body)
  refuse("b", "c")
  vi.advanceTimersByTime(100)
  expect(document.activeElement?.id).toBe("b")
})

test("a refusal that belongs to no field leaves the focus alone, and nothing waits on", () => {
  vi.useFakeTimers()
  const f = form()
  focusFirstInvalid(f)
  vi.advanceTimersByTime(5000)
  expect(vi.getTimerCount()).toBe(0)
  refuse("a")
  vi.advanceTimersByTime(5000)
  expect(document.activeElement).toBe(document.body)
})

test("a form whose dialog closes, as after a corrected field, gets no focus", () => {
  vi.useFakeTimers()
  const f = form()
  refuse("a")
  document.body.dataset.state = "closed"
  focusFirstInvalid(f)
  vi.advanceTimersByTime(5000)
  expect(document.activeElement).toBe(document.body)
  delete document.body.dataset.state
})

test("a form that is gone is not looked at again", () => {
  vi.useFakeTimers()
  const f = form()
  focusFirstInvalid(f)
  vi.advanceTimersByTime(20)
  f.remove()
  vi.advanceTimersByTime(20)
  expect(vi.getTimerCount()).toBe(0)
})
