import { cn } from "darkraise-ui/lib"
import { moduleFace } from "@/modules/registry"

export function ModuleIcon({ module, dimmed, className }: { module: string; dimmed?: boolean; className?: string }) {
  const { icon: Icon, label } = moduleFace(module)
  return (
    <span
      role="img"
      aria-label={dimmed ? `${label} (unavailable)` : label}
      data-module-icon={module}
      className={cn("inline-flex shrink-0", dimmed && "opacity-40", className)}
    >
      <Icon aria-hidden className="size-4" />
    </span>
  )
}
