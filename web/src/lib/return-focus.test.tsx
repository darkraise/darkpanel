import { useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from "react"
import { describe, expect, it } from "vitest"
import { act, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { useHandOver, useReopenFocus } from "./return-focus"

function Form() {
  const [hidden, setHidden] = useState(false)
  const submit = useReopenFocus(hidden)
  return (
    <>
      <Dialog open={!hidden}>
        <DialogContent>
          <DialogTitle>Add a user</DialogTitle>
          <Input aria-label="Name" />
          <Button ref={submit} onClick={() => setHidden(true)}>
            Review change
          </Button>
        </DialogContent>
      </Dialog>
      {hidden && <Button onClick={() => setHidden(false)}>Back</Button>}
    </>
  )
}

describe("useReopenFocus", () => {
  it("opens on the first field, and reopens on the submit button", async () => {
    const user = userEvent.setup()
    render(<Form />)
    expect(document.activeElement).toBe(screen.getByLabelText("Name"))
    await user.click(screen.getByRole("button", { name: "Review change" }))
    await user.click(screen.getByRole("button", { name: "Back" }))
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Review change" }))
  })
})

function Going({ onDone, next }: { onDone: () => void; next?: RefObject<HTMLElement | null> }) {
  const button = useRef<HTMLButtonElement>(null)
  useHandOver(button, next)
  return (
    <button ref={button} onClick={onDone}>
      Retry
    </button>
  )
}

// Gone shows before until Retry was pressed, and after from then on.
function Gone({ before, after }: { before: (retry: ReactNode) => ReactNode; after: ReactNode }) {
  const [done, setDone] = useState(false)
  return done ? after : before(<Going onDone={() => setDone(true)} />)
}

function Greedy() {
  const field = useRef<HTMLInputElement>(null)
  useLayoutEffect(() => field.current?.focus(), [])
  return <input ref={field} aria-label="Name" />
}

describe("useHandOver", () => {
  const press = async () => {
    screen.getByRole("button", { name: "Retry" }).focus()
    await userEvent.setup().keyboard("{Enter}")
    await act(() => Promise.resolve())
  }

  it("gives the first heading of a page that showed only the failure", async () => {
    render(<Gone before={(retry) => <div>{retry}</div>} after={<h1>web-1</h1>} />)
    await press()
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "web-1" }))
  })

  it("leaves the focus to what took it in the same step", async () => {
    render(<><h1>Page</h1><Gone before={(retry) => <div>{retry}</div>} after={<Greedy />} /></>)
    await press()
    expect(document.activeElement).toBe(screen.getByLabelText("Name"))
  })

  it("leaves a link that takes it among those that Tab reaches", async () => {
    function Row() {
      const name = useRef<HTMLAnchorElement>(null)
      const [done, setDone] = useState(false)
      return (
        <>
          <a ref={name} href="/web">web</a>
          {!done && <Going next={name} onDone={() => setDone(true)} />}
        </>
      )
    }
    render(<Row />)
    await press()
    const link = screen.getByRole("link", { name: "web" })
    expect([document.activeElement === link, link.hasAttribute("tabindex")]).toEqual([true, false])
  })

  it("gives what is around a labelled group that goes as a whole", async () => {
    function Card({ onDone }: { onDone: () => void }) {
      const card = useRef<HTMLElement>(null)
      useHandOver(card)
      return (
        <section ref={card} aria-label="Project web">
          <button onClick={onDone}>Retry</button>
        </section>
      )
    }
    function List() {
      const [done, setDone] = useState(false)
      return <div role="tabpanel" aria-label="Unknown">{!done && <Card onDone={() => setDone(true)} />}</div>
    }
    render(<><h1>Page</h1><List /></>)
    await press()
    expect(document.activeElement).toBe(screen.getByRole("tabpanel"))
  })

  it("stays out of the page behind a dialog that goes with the button", async () => {
    render(<><h1>Page</h1><Gone before={(retry) => <div role="dialog" aria-label="Form">{retry}</div>} after={null} /></>)
    await press()
    expect(document.activeElement).toBe(document.body)
  })
})
