import type { ReactNode } from "react"
import { Link } from "react-router"
import { useActionTitle } from "@/lib/use-action-title"

// Managed is a reason with the page that manages what it is about.
export function Managed({ text, page, pageTitle }: { text: string; page: string; pageTitle: string }) {
  return (
    <>
      {`${text}; managed on the page `}
      <Link to={page} className="underline underline-offset-4">
        {pageTitle}
      </Link>
    </>
  )
}

function ToChange({ id, children }: { id: string; children: ReactNode }) {
  return (
    <Link to={`/changes/${encodeURIComponent(id)}`} className="underline underline-offset-4">
      {children}
    </Link>
  )
}

const sentence = (text: string) => `${text.charAt(0).toUpperCase()}${text.slice(1)}.`

// The change that a refusal names, such as "docker.compose.update of shop (change c2)", or
// a word that hides which one it is.
const CHANGE = String.raw`(?:(?<action>[a-z][\w-]*(?:\.[\w-]+)+)(?: of (?<object>.+))? \(change (?<id>[^\s(),]+)(?:, a step of composite (?<whole>[^\s(),]+))?\))`
const LOCKED = new RegExp(String.raw`^(?:${CHANGE}|(?<other>.+?)) (?<state>is still running|waits for its confirmation|needs repair) and holds the lock \S+; (?<advice>.+)$`, "s")
const TAKEN = new RegExp(String.raw`^(?:step \S+ \([^()]+\): )?lock \S+ was taken by a later change(?:, ${CHANGE}(?:[;,] (?<advice>.+))?)?$`, "s")

// Refusal is a refusal of the controller. The page that it may end with is a link, and so is
// the change that stands in the way, which the engine names by its action, its id and a lock.
export function Refusal({ text }: { text: string }) {
  const titleOf = useActionTitle()
  const [, reason = "", pageTitle = "", page] = /^(.*); managed on the page "([^"]+)" \((\/[a-z][^\s()]*)\)$/s.exec(text) ?? []
  if (page !== undefined) return <Managed text={reason} page={page} pageTitle={pageTitle} />
  const locked = LOCKED.exec(text)?.groups
  const { action, object, id, whole, other, state, advice } = locked ?? TAKEN.exec(text)?.groups ?? {}
  const change = action !== undefined && id !== undefined && <ToChange id={id}>{object === undefined ? titleOf(action) : `${titleOf(action)} (${object})`}</ToChange>
  if (locked !== undefined) {
    return (
      <>
        {change === false ? sentence(`${other} ${state}`) : <>{`Another change ${state}: `}{change}.</>}
        {` ${sentence(advice ?? "")}`}
      </>
    )
  }
  if (!TAKEN.test(text)) return text
  if (change === false) return "A later change stands in the way."
  return (
    <>
      {"A later change stands in the way: "}
      {change}
      {"."}
      {whole !== undefined && (
        <>
          {" It is a step of "}
          <ToChange id={whole}>a larger change</ToChange>
          {"."}
        </>
      )}
      {advice !== undefined && ` ${sentence(advice.replace("which cannot be undone;", "it cannot be undone:").replace("the composite", "that"))}`}
    </>
  )
}
