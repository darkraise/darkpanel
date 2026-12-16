import { createRequire } from "node:module"
import type { Page } from "@playwright/test"

// The measurements the screenshot walks run on a settled page.
const axePath = createRequire(createRequire(import.meta.url).resolve("vitest-axe")).resolve("axe-core/axe.min.js")

// Wait for every finite animation and transition to end, so a screenshot
// shows the settled state.
export async function settle(page: Page) {
  await page.waitForFunction(() => document.getAnimations().every((a) => a.playState !== "running" || a.effect?.getComputedTiming().iterations === Infinity))
}

// The elements that run past the viewport's right edge outside a box the
// user can scroll sideways.
export async function escaping(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = []
    const w = window.innerWidth
    for (const el of document.querySelectorAll<HTMLElement>("body *")) {
      const r = el.getBoundingClientRect()
      if (r.width === 0 || r.height === 0 || r.right <= w + 1 || r.width <= 1 || r.height <= 1) continue
      if (el.closest("[data-sonner-toaster], .sr-only")) continue
      let p = el.parentElement
      let scrolls = false
      while (p !== null && p !== document.body) {
        const o = getComputedStyle(p).overflowX
        if (o === "auto" || o === "scroll") {
          scrolls = true
          break
        }
        p = p.parentElement
      }
      if (!scrolls) out.push(`${el.tagName.toLowerCase()}${el.id !== "" ? `#${el.id}` : ""}: ${(el.textContent ?? "").trim().slice(0, 40)} (right ${Math.round(r.right)} > ${w})`)
    }
    return out.slice(0, 6)
  })
}

// Text in a cell or card that runs past its own box (a clipped value), outside
// a box the user can scroll sideways.
export async function clipped(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = []
    for (const box of document.querySelectorAll<HTMLElement>("main td, main [role='group'], main li")) {
      if (box.tagName === "TD" && getComputedStyle(box).display === "table-cell") continue
      let up = box.parentElement
      let scrolls = false
      while (up !== null && up !== document.body) {
        const o = getComputedStyle(up).overflowX
        if (o === "auto" || o === "scroll") scrolls = true
        up = up.parentElement
      }
      if (scrolls) continue
      const range = document.createRange()
      range.selectNodeContents(box)
      const inner = range.getBoundingClientRect()
      const outer = box.getBoundingClientRect()
      if (outer.width === 0 || inner.width === 0) continue
      if (inner.left < outer.left - 1 || inner.right > outer.right + 1) out.push(`${box.tagName}: ${(box.textContent ?? "").slice(0, 40)}`)
    }
    return out.slice(0, 6)
  })
}

// Text that runs out of its table cell over the next one. clipped() leaves
// table cells to this check, which measures each text node against its own
// cell, scroller or not; text an element clips on purpose (an ellipsis, a
// scroll box) is skipped.
export async function overprinted(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = []
    for (const cell of document.querySelectorAll<HTMLElement>("main td")) {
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

// Text a table squeezed into a column too narrow to read: a text of 12 or
// more characters that averages fewer than 12 characters per line. Text an
// element clips on purpose is skipped, as in overprinted().
export async function squeezed(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = []
    for (const cell of document.querySelectorAll<HTMLElement>("main td")) {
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
