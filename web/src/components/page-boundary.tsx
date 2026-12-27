import { Component, useEffect, type ReactNode } from "react"
import { useLocation } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"

const RELOADED_FOR = "darkpanel.reloaded-for"

// What Chromium, Firefox and Safari say of a code file that did not come, or that came
// as a web page.
const CODE_FILE = /dynamically imported module|importing a module script failed|unable to preload css|not a valid javascript mime type/i

// entryOf is the address of the page's first code file, which every version names anew.
function entryOf(page: Document): string | null {
  return page.querySelector('script[type="module"][src]')?.getAttribute("src") ?? null
}

// reloadOnce reloads the page when the controller serves another version of it than the
// one that runs here, once for each version.
async function reloadOnce(reload: () => void): Promise<void> {
  const response = await fetch("/", { cache: "no-store" })
  if (!response.ok) return
  const served = entryOf(new DOMParser().parseFromString(await response.text(), "text/html"))
  if (served === null || served === entryOf(document) || sessionStorage.getItem(RELOADED_FOR) === served) return
  sessionStorage.setItem(RELOADED_FOR, served)
  reload()
}

function PageFailed({ codeFile, reload }: { codeFile: boolean; reload: () => void }) {
  useEffect(() => {
    if (codeFile) reloadOnce(reload).catch(() => undefined)
  }, [codeFile, reload])
  return (
    <div role="alert">
      <EmptyState
        title={codeFile ? "This page could not be loaded" : "This page stopped working"}
        description={codeFile ? "Check that the controller is running, then reload." : "Reload to open it again. The browser's console names the fault."}
        action={<Button onClick={reload}>Reload</Button>}
      />
    </div>
  )
}

interface BoundaryProps {
  path: string
  reload: () => void
  children: ReactNode
}

class Boundary extends Component<BoundaryProps, { error: unknown; path: string }> {
  state = { error: null as unknown, path: this.props.path }

  static getDerivedStateFromError(error: unknown) {
    return { error: error ?? new Error("unknown") }
  }

  static getDerivedStateFromProps({ path }: BoundaryProps, state: { path: string }) {
    return path === state.path ? null : { error: null, path }
  }

  render() {
    const { error } = this.state
    if (error === null) return this.props.children
    return <PageFailed codeFile={error instanceof Error && CODE_FILE.test(error.message)} reload={this.props.reload} />
  }
}

const reloadPage = () => window.location.reload()

// PageBoundary shows, in place of children that failed to load or to draw, what to do.
// Another address gets a new try.
export function PageBoundary({ reload = reloadPage, children }: { reload?: () => void; children: ReactNode }) {
  const { pathname } = useLocation()
  return (
    <Boundary path={pathname} reload={reload}>
      {children}
    </Boundary>
  )
}
