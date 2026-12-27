import { useState } from "react"
import { useNavigate } from "react-router"
import { toast } from "darkraise-ui/components/sonner"
import { MONITORS_QUERY_KEY } from "@/api/client"
import { useFocusFallback } from "@/lib/return-focus"
import { useReviews, type Review } from "@/lib/reviews"
import type { Monitor, Place } from "./types"

// Form is what has questions of its own before its change can be planned.
export type Form = { kind: "add" | "suggest" } | { kind: "edit"; monitor: Monitor } | { kind: "pause"; monitors: Monitor[] }

// Ask is what a button of the pages asks for.
export type Ask = Form | { kind: "delete"; monitor: Monitor } | { kind: "resume"; monitors: Monitor[] } | { kind: "enable"; place: Place }

type Named = Pick<Monitor, "name">
const ids = (monitors: Monitor[]) => monitors.map((m) => m.id)
export const named = (monitors: Named[]) => (monitors.length === 1 ? monitors[0]!.name : `${monitors.length} monitors`)
export const told = (monitors: Named[], done: string) => `${monitors.length === 1 ? "Monitor " : ""}${named(monitors)} ${done}`

// pauseOf pauses for minutes, or with 0 until somebody resumes.
export function pauseOf(monitors: Monitor[], minutes: number): Review {
  return { action: "monitors.monitor.pause", title: `Pause ${named(monitors)}`, input: { ids: ids(monitors), minutes }, done: told(monitors, "paused") }
}

function resumeOf(monitors: Monitor[]): Review {
  return { action: "monitors.monitor.resume", title: `Resume ${named(monitors)}`, input: { ids: ids(monitors) }, done: told(monitors, "resumed") }
}

function deleteOf(monitor: Monitor): Review {
  return { action: "monitors.monitor.delete", title: `Delete ${monitor.name}`, input: { id: monitor.id }, done: told([monitor], "deleted") }
}

function enableOn({ id, name }: Place): Review {
  return { action: "core.module.enable", title: `Enable monitors on ${name}`, input: { hostId: id, moduleId: "monitors" }, done: `Monitors enabled on ${name}` }
}

// useAsk answers what the buttons of a page ask for; MonitorDialogs shows it.
// With leave a deletion leads back to the list.
export function useAsk({ leave = false }: { leave?: boolean } = {}) {
  const navigate = useNavigate()
  const [form, setForm] = useState<Form | null>(null)
  const close = () => setForm(null)
  const reviews = useReviews<Review>({ queryKey: MONITORS_QUERY_KEY, onLeave: close })
  useFocusFallback(form !== null || reviews.review !== null)

  function remove(monitor: Monitor) {
    const review = deleteOf(monitor)
    const next = () => {
      toast.success(review.done)
      void navigate("/monitors")
    }
    reviews.open(leave ? { ...review, next } : review)
  }

  function ask(a: Ask) {
    if (a.kind === "resume") reviews.open(resumeOf(a.monitors))
    else if (a.kind === "enable") reviews.open(enableOn(a.place))
    else if (a.kind === "delete") remove(a.monitor)
    else setForm(a)
  }

  return { ask, form, close, reviews }
}
