import { Link } from "react-router"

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

// Refusal is a refusal of the controller. The page that it may end with is a link.
export function Refusal({ text }: { text: string }) {
  const [, reason = "", pageTitle = "", page] = /^(.*); managed on the page "([^"]+)" \((\/[a-z][^\s()]*)\)$/s.exec(text) ?? []
  return page === undefined ? text : <Managed text={reason} page={page} pageTitle={pageTitle} />
}
