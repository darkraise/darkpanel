import { useEffect, useLayoutEffect, useRef } from "react"

// The kit's class that fades the ends of a strip which useTabStrip marks.
export const TAB_STRIP = "dr-scroll-edges max-w-full justify-start overflow-x-auto"

// useTabStrip is for a list of tabs that may be wider than the screen: it brings the chosen
// one into sight, and tells the fade at which end more of them follow.
export function useTabStrip(chosen: string) {
  const strip = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const list = strip.current
    const tab = list?.querySelector<HTMLElement>("[aria-selected=true]")
    if (list && tab) list.scrollLeft = tab.offsetLeft - (list.clientWidth - tab.offsetWidth) / 2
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
  }, [])
  return strip
}
