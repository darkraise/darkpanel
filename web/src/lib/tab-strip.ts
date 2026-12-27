import { useEffect, useLayoutEffect, useRef } from "react"

// The kit's class that fades the ends of a strip which useTabStrip marks.
export const TAB_STRIP = "dr-scroll-edges max-w-full justify-start overflow-x-auto"

function mark(list: HTMLElement) {
  list.toggleAttribute("data-overflow-start", list.scrollLeft > 1)
  list.toggleAttribute("data-overflow-end", list.scrollWidth - list.clientWidth - list.scrollLeft > 1)
}

function centre(list: HTMLElement, tab: Element) {
  const box = list.getBoundingClientRect()
  const at = tab.getBoundingClientRect()
  list.scrollLeft += at.left + at.width / 2 - (box.left + box.width / 2)
}

// useTabStrip is for a row of tabs, or of links to pages, that may be wider than the screen:
// it brings the chosen one into sight, which on a phone may be all that names the page, and
// tells the fade at which end more of them follow.
export function useTabStrip<T extends HTMLElement = HTMLDivElement>(chosen: string) {
  const strip = useRef<T>(null)
  useLayoutEffect(() => {
    const list = strip.current
    const tab = list?.querySelector("[aria-selected=true], [aria-current=page]")
    if (!list || !tab) return
    centre(list, tab)
    // The arrows that the marks bring take their room from the strip.
    mark(list)
    centre(list, tab)
  }, [chosen])
  useEffect(() => {
    const list = strip.current
    if (list === null) return
    const again = () => mark(list)
    again()
    list.addEventListener("scroll", again, { passive: true })
    window.addEventListener("resize", again)
    return () => {
      list.removeEventListener("scroll", again)
      window.removeEventListener("resize", again)
    }
  }, [chosen])
  return strip
}
