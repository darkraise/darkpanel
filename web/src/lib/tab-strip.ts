import { useEffect, useLayoutEffect, useRef } from "react"

// The kit's class that fades the ends of a strip which useTabStrip marks.
export const TAB_STRIP = "dr-scroll-edges max-w-full justify-start overflow-x-auto"

// useTabStrip is for a row of tabs, or of links to pages, that may be wider than the screen:
// it brings the chosen one into sight, which on a phone may be all that names the page, and
// tells the fade at which end more of them follow.
export function useTabStrip<T extends HTMLElement = HTMLDivElement>(chosen: string) {
  const strip = useRef<T>(null)
  useLayoutEffect(() => {
    const list = strip.current
    const tab = list?.querySelector("[aria-selected=true], [aria-current=page]")
    if (!list || !tab) return
    const box = list.getBoundingClientRect()
    const at = tab.getBoundingClientRect()
    list.scrollLeft += at.left + at.width / 2 - (box.left + box.width / 2)
  }, [chosen])
  useEffect(() => {
    const list = strip.current
    if (list === null) return
    const mark = () => {
      list.toggleAttribute("data-overflow-start", list.scrollLeft > 1)
      list.toggleAttribute("data-overflow-end", list.scrollWidth - list.clientWidth - list.scrollLeft > 1)
    }
    mark()
    list.addEventListener("scroll", mark, { passive: true })
    window.addEventListener("resize", mark)
    return () => {
      list.removeEventListener("scroll", mark)
      window.removeEventListener("resize", mark)
    }
  }, [chosen])
  return strip
}
