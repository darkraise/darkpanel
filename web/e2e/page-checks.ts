import { createRequire } from "node:module"
import type { Page } from "@playwright/test"

// The measurements the screenshot walks run on a settled page.
const axePath = createRequire(createRequire(import.meta.url).resolve("vitest-axe")).resolve("axe-core/axe.min.js")

// Wait for every finite animation and transition to end, so a screenshot
// shows the settled state.
export async function settle(page: Page) {
  await page.waitForFunction(() => document.getAnimations().every((a) => a.playState !== "running" || a.effect?.getComputedTiming().iterations === Infinity))
}

// The boxes that hold a page, a dialog, a sheet or a menu. They scroll up and
// down, and CSS then lets them scroll sideways as well, so whatever is too
// wide for one hides behind a sideways scroll instead of leaving the window.
const FRAMES = "main, [role='dialog'], [role='alertdialog'], [role='menu'], [role='listbox']"

// The elements that run past the right edge of the frame they stand in,
// outside a box in it that the user can scroll sideways.
export async function escaping(page: Page): Promise<string[]> {
  return page.evaluate((frames) => {
    const out: string[] = []
    const scrolls = (el: Element) => /auto|scroll/.test(getComputedStyle(el).overflowX)
    const name = (el: Element) => `${el.tagName.toLowerCase()}${el.id !== "" ? `#${el.id}` : ""}: ${(el.textContent ?? "").trim().slice(0, 40)}`
    for (const el of document.querySelectorAll<HTMLElement>("body *")) {
      const r = el.getBoundingClientRect()
      if (r.width <= 1 || r.height <= 1) continue
      if (el.closest("[data-sonner-toaster], .sr-only")) continue
      let p = el.parentElement
      while (p !== null && p !== document.body && !p.matches(frames) && !scrolls(p)) p = p.parentElement
      if (p !== null && p !== document.body && !p.matches(frames)) continue
      const edge = p === null || p === document.body ? window.innerWidth : p.getBoundingClientRect().left + p.clientLeft + p.clientWidth
      if (r.right > edge + 1) out.push(`${name(el)} (right ${Math.round(r.right)} > ${Math.round(edge)})`)
    }
    for (const frame of document.querySelectorAll<HTMLElement>(frames)) {
      if (scrolls(frame) && frame.scrollWidth > frame.clientWidth + 1) out.unshift(`${frame.tagName.toLowerCase()} scrolls sideways by ${frame.scrollWidth - frame.clientWidth} px`)
    }
    return out.slice(0, 6)
  }, FRAMES)
}

// Text in a cell or card that runs past its own box (a clipped value), outside
// a box in its frame that the user can scroll sideways. Text an element inside
// the box clips on purpose (an ellipsis, a scroll box) is skipped.
export async function clipped(page: Page): Promise<string[]> {
  return page.evaluate((frames) => {
    const out: string[] = []
    const clips = (el: Element) => getComputedStyle(el).overflowX !== "visible"
    for (const box of document.querySelectorAll<HTMLElement>("td, [role='group'], li")) {
      const frame = box.closest(frames)
      if (frame === null || clips(box)) continue
      if (box.tagName === "TD" && getComputedStyle(box).display === "table-cell") continue
      let up = box.parentElement
      while (up !== null && up !== frame && !clips(up)) up = up.parentElement
      if (up !== frame) continue
      const outer = box.getBoundingClientRect()
      if (outer.width <= 1) continue
      const walk = document.createTreeWalker(box, NodeFilter.SHOW_TEXT)
      for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
        if ((node.textContent ?? "").trim() === "") continue
        let inside = node.parentElement
        while (inside !== null && inside !== box && !clips(inside)) inside = inside.parentElement
        if (inside !== box) continue
        const range = document.createRange()
        range.selectNodeContents(node)
        const inner = range.getBoundingClientRect()
        if (inner.width > 0 && (inner.left < outer.left - 1 || inner.right > outer.right + 1)) {
          out.push(`${box.tagName}: ${(node.textContent ?? "").trim().slice(0, 40)} (right ${Math.round(inner.right)} > ${Math.round(outer.right)})`)
          break
        }
      }
    }
    return out.slice(0, 6)
  }, FRAMES)
}

// Text that runs out of its table cell over the next one. clipped() leaves
// table cells to this check, which measures each text node against its own
// cell, scroller or not; text an element clips on purpose (an ellipsis, a
// scroll box) is skipped.
export async function overprinted(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = []
    for (const cell of document.querySelectorAll<HTMLElement>("main td, [role='dialog'] td")) {
      if (getComputedStyle(cell).display !== "table-cell") continue
      const outer = cell.getBoundingClientRect()
      if (outer.width === 0) continue
      const walk = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT)
      for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
        if ((node.textContent ?? "").trim() === "") continue
        let clips = false
        for (let up = node.parentElement; up !== null; up = up.parentElement) {
          if (getComputedStyle(up).overflowX !== "visible") clips = true
          if (up === cell) break
        }
        if (clips) continue
        const range = document.createRange()
        range.selectNodeContents(node)
        const inner = range.getBoundingClientRect()
        if (inner.width === 0) continue
        if (inner.left < outer.left - 1 || inner.right > outer.right + 1) {
          out.push(`td: ${(node.textContent ?? "").trim().slice(0, 40)} (${Math.round(inner.right - outer.right)} px past its cell)`)
          break
        }
      }
    }
    return out.slice(0, 6)
  })
}

// Tables whose frame hides a part of them. The kit lets a table scroll in its
// frame, so escaping() and clipped() pass over what lies outside of it.
export async function cutOff(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>(".dr-table-wrapper")]
      .filter((frame) => frame.scrollWidth > frame.clientWidth + 1)
      .map((frame) => `${frame.querySelector("table")?.getAttribute("aria-label")}: ${frame.scrollWidth - frame.clientWidth} px hidden`)
      .slice(0, 6),
  )
}

// Text a table squeezed into a column too narrow to read: a text of 12 or
// more characters that averages fewer than 12 characters per line. Text an
// element clips on purpose is skipped, as in overprinted().
export async function squeezed(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = []
    for (const cell of document.querySelectorAll<HTMLElement>("main td, [role='dialog'] td")) {
      if (getComputedStyle(cell).display !== "table-cell") continue
      const walk = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT)
      for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
        const text = (node.textContent ?? "").trim()
        if (text.length < 12) continue
        let clips = false
        for (let up = node.parentElement; up !== null; up = up.parentElement) {
          if (getComputedStyle(up).overflowX !== "visible") clips = true
          if (up === cell) break
        }
        if (clips) continue
        const range = document.createRange()
        range.selectNodeContents(node)
        const lines = new Set([...range.getClientRects()].filter((r) => r.width > 0).map((r) => Math.round(r.top))).size
        if (lines > 1 && text.length / lines < 12) {
          out.push(`td: ${text.slice(0, 40)} (${lines} lines, ${Math.round(text.length / lines)} characters each)`)
          break
        }
      }
    }
    return out.slice(0, 6)
  })
}

// The chosen tabs that their list, which scrolls on a phone, does not show whole.
export async function lostTabs(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll("[role=tab][aria-selected=true]")].flatMap((tab) => {
      const [box, list] = [tab, tab.closest("[role=tablist]")!].map((el) => el.getBoundingClientRect())
      return box!.left >= list!.left - 1 && box!.right <= list!.right + 1 ? [] : [tab.textContent]
    }),
  )
}

// WCAG 2.1 A and AA through axe, colour contrast included.
export async function axeScan(page: Page): Promise<string[]> {
  if (!(await page.evaluate(() => "axe" in window))) await page.addScriptTag({ path: axePath })
  return page.evaluate(async () => {
    type Result = { violations: { id: string; impact: string; nodes: { target: unknown[]; html: string; any: { message: string }[] }[] }[] }
    const axe = (window as unknown as { axe: { run: (c: Document, o: object) => Promise<Result> } }).axe
    const result = await axe.run(document, { runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"] }, resultTypes: ["violations"] })
    return result.violations.flatMap((v) => v.nodes.map((n) => `${v.id} (${v.impact}): ${n.target.join(" ")} ${n.html.slice(0, 90)} ${n.any[0]?.message ?? ""}`))
  })
}
