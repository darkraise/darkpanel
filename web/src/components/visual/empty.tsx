import type { ReactNode } from "react"
import type { LucideIcon } from "lucide-react"
import { EmptyState } from "darkraise-ui/components/empty-state"

export interface EmptyProps {
  icon: LucideIcon
  // What there is none of, such as "No monitors yet".
  title: string
  // One line, at most 90 characters.
  description?: ReactNode
  // The one button that ends the state; left out for who may not press it.
  action?: ReactNode
  // A heading for screen readers, where nothing visible stands between the page's h1 and
  // the h3 that the title is.
  heading?: string
}

// Empty is the state of a list or a page without content: an icon, one line and one action.
export function Empty({ icon: Icon, title, description, action, heading }: EmptyProps) {
  return (
    <>
      {heading !== undefined && <h2 className="sr-only">{heading}</h2>}
      <EmptyState icon={<Icon aria-hidden />} title={title} description={description} action={action} />
    </>
  )
}

export interface NotInstalledProps extends Pick<EmptyProps, "icon" | "description" | "action" | "heading"> {
  // The program as its makers write it, such as "Tailscale".
  name: string
}

// NotInstalled stands in place of the page of a program that the host lacks.
export function NotInstalled({ name, ...rest }: NotInstalledProps) {
  return <Empty title={`${name} is not installed`} {...rest} />
}
