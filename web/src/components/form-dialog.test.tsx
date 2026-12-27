import { useState } from "react"
import { createEvent, fireEvent, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test, vi } from "vitest"
import { expectNoAxeViolations } from "@/test/a11y"
import { makeChange, makePlan, renderWithProviders, stubFetch } from "@/test/utils"
import { ChangeDialog } from "./change-dialog"
import { CheckField, FormDialog, Picker, TextField, type CheckFieldProps, type FormDialogProps } from "./form-dialog"

// said is what stands under a field and is read out with it.
const said = (field: HTMLElement) => {
  const id = field.getAttribute("aria-describedby")
  return id === null ? null : (document.getElementById(id)?.textContent ?? "")
}

describe("FormDialog", () => {
  const form = (props: Partial<FormDialogProps>) => (
    <FormDialog title="Relays" description="Which servers forward traffic." hidden={false} onCancel={() => {}} onSubmit={() => {}} {...props}>
      <p>Pick the servers.</p>
    </FormDialog>
  )

  test("its button has the words of the change it asks for", () => {
    const { rerender } = renderWithProviders(form({}))
    expect(screen.getByRole("button", { name: "Review change" }).getAttribute("type")).toBe("submit")
    rerender(form({ submit: "Update the relay list" }))
    expect(screen.getByRole("button", { name: "Update the relay list" }).getAttribute("type")).toBe("submit")
    expect(screen.queryByRole("button", { name: "Review change" })).toBeNull()
  })

  test.each([undefined, null, false, "", [[]], [[false, ""]]])("draws no box around a refusal of nothing: %j", (refused) => {
    renderWithProviders(form({ refused }))
    expect(screen.queryByRole("alert")).toBeNull()
  })

  test("what was refused can hold a link", async () => {
    renderWithProviders(form({ refused: <>app.example.com is a tunnel host name; managed on the page <a href="/cloudflare/hostnames">Hostnames</a></> }))
    const alert = screen.getByRole("alert")
    expect(alert.textContent).toBe("app.example.com is a tunnel host name; managed on the page Hostnames")
    expect(within(alert).getByRole("link", { name: "Hostnames" })).toBeTruthy()
    await expectNoAxeViolations(screen.getByRole("dialog"))
  })
})

describe("a filled FormDialog", () => {
  function Form({ onCancel, onSubmit = () => {}, late }: { onCancel: () => void; onSubmit?: () => void; late?: string }) {
    const [name, setName] = useState("")
    const [on, setOn] = useState(false)
    const [reviewed, setReviewed] = useState(false)
    return (
      <>
        <FormDialog
          title="Add job"
          description="Runs a command."
          hidden={reviewed}
          missing={name === "" ? "Enter a name" : undefined}
          onCancel={onCancel}
          onSubmit={() => {
            onSubmit()
            setReviewed(true)
          }}
        >
          <TextField id="name" label="Name" value={name} onChange={setName} />
          <TextField id="host" label="Host" value={late ?? ""} onChange={() => {}} />
          <CheckField id="late" label="Catch up" checked={on} onChange={setOn} />
        </FormDialog>
        {reviewed && <ChangeDialog open onOpenChange={() => setReviewed(false)} title="Add x" target={{ name: "jobs.job.create", version: 1 }} plan={makePlan("jobs.job.create")} />}
      </>
    )
  }
  const asked = () => screen.queryByRole("alert")?.textContent ?? null
  const press = (name: string) => userEvent.click(screen.getByRole("button", { name }))

  test("asks before it is thrown away, and goes on where it was", async () => {
    const onCancel = vi.fn()
    renderWithProviders(<Form onCancel={onCancel} />)
    const user = userEvent.setup()
    await user.type(screen.getByLabelText("Name"), "x")
    await user.keyboard("{Escape}")
    expect(asked()).toBe("Discard your changes?")
    expect(document.activeElement?.textContent).toBe("Keep editing")
    await expectNoAxeViolations(screen.getByRole("dialog"))
    await user.keyboard("{Escape}")
    expect(asked()).toBeNull()
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Name")))
    await press("Cancel")
    await press("Keep editing")
    expect([asked(), onCancel.mock.calls.length]).toEqual([null, 0])
    await press("Cancel")
    await press("Discard changes")
    expect(onCancel).toHaveBeenCalledOnce()
  })

  test("asks for a box that was ticked, and not once it is as before", async () => {
    const onCancel = vi.fn()
    renderWithProviders(<Form onCancel={onCancel} />)
    const user = userEvent.setup()
    await user.click(screen.getByRole("checkbox", { name: "Catch up" }))
    await user.keyboard("{Escape}")
    expect(asked()).toBe("Discard your changes?")
    await press("Keep editing")
    await user.click(screen.getByRole("checkbox", { name: "Catch up" }))
    await user.keyboard("{Escape}")
    expect(onCancel).toHaveBeenCalledOnce()
  })

  test("closes at once when only what loads by itself changed it", async () => {
    const onCancel = vi.fn()
    const { rerender } = renderWithProviders(<Form onCancel={onCancel} />)
    rerender(<Form onCancel={onCancel} late="web-1" />)
    await userEvent.keyboard("{Escape}")
    expect(onCancel).toHaveBeenCalledOnce()
  })

  test("asks before a link leaves the page, and before a reload", async () => {
    const onCancel = vi.fn()
    renderWithProviders(
      <>
        <a href="/alerts">Alerts</a>
        <Form onCancel={onCancel} />
      </>,
    )
    const reload = () => {
      const e = new Event("beforeunload", { cancelable: true })
      window.dispatchEvent(e)
      return e.defaultPrevented
    }
    expect(reload()).toBe(false)
    await userEvent.type(screen.getByLabelText("Name"), "x")
    expect(reload()).toBe(true)
    fireEvent.click(screen.getByText("Alerts"))
    expect(asked()).toBe("Discard your changes?")
    expect(onCancel).not.toHaveBeenCalled()
  })

  test("asks during the review as well, in the form, which comes back for it", async () => {
    stubFetch({ "POST /api/v1/actions/jobs.job.create/v1/apply": { body: makeChange("jobs.job.create", null) } })
    const onCancel = vi.fn()
    renderWithProviders(
      <>
        <a href="/alerts">Alerts</a>
        <Form onCancel={onCancel} />
      </>,
    )
    const reload = () => !window.dispatchEvent(new Event("beforeunload", { cancelable: true }))
    await userEvent.type(screen.getByLabelText("Name"), "x")
    await press("Review change")
    await screen.findByLabelText("Planned changes")
    expect(reload()).toBe(true)
    fireEvent.click(screen.getByText("Alerts"))
    await waitFor(() => expect(asked()).toBe("Discard your changes?"))
    await waitFor(() => expect(document.activeElement?.textContent).toBe("Keep editing"))
    await press("Keep editing")
    expect(screen.getByLabelText<HTMLInputElement>("Name").value).toBe("x")
    await waitFor(() => expect(document.activeElement?.textContent).toBe("Review change"))
    expect(onCancel).not.toHaveBeenCalled()
    await press("Review change")
    await userEvent.click(await screen.findByRole("button", { name: "Apply" }))
    await screen.findByTestId("change-done")
    expect(reload()).toBe(false)
  })

  test("a wrong field gets the focus from the button that was pressed", async () => {
    function Wrong() {
      const [error, setError] = useState<string>()
      return (
        <FormDialog title="Add job" description="Runs a command." hidden={false} onCancel={() => {}} onSubmit={() => setError("Enter a name")}>
          <TextField id="name" label="Name" value="" error={error} onChange={() => {}} />
        </FormDialog>
      )
    }
    renderWithProviders(<Wrong />)
    await press("Review change")
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Name")))
  })

  test("says what is missing in place of sending, and stands behind its review", async () => {
    const onSubmit = vi.fn()
    renderWithProviders(<Form onCancel={() => {}} onSubmit={onSubmit} />)
    await press("Review change")
    expect([asked(), onSubmit.mock.calls.length]).toEqual(["Enter a name", 0])
    await userEvent.type(screen.getByLabelText("Name"), "x")
    expect(asked()).toBeNull()
    await press("Review change")
    await screen.findByLabelText("Planned changes")
    await press("Back")
    expect((await screen.findByLabelText<HTMLInputElement>("Name")).value).toBe("x")
    await userEvent.keyboard("{Escape}")
    expect(asked()).toBe("Discard your changes?")
  })
})

describe("TextField", () => {
  const SEVERAL = "The pasted text has several lines and was left out: a password is one line"

  function Field({ secret, error }: { secret?: boolean; error?: string }) {
    const [value, setValue] = useState("")
    return <TextField id="password" label="Password or token" secret={secret} value={value} error={error} note="Never shown again after you save." onChange={setValue} />
  }
  const field = () => screen.getByLabelText<HTMLInputElement>("Password or token")

  test("a secret leaves out a pasted text of several lines and says so until something is typed", async () => {
    const { container } = renderWithProviders(<Field secret error="Enter the password or token" />)
    const user = userEvent.setup()
    await user.click(field())
    await user.paste("one\ntwo")
    expect([field().value, said(field()), field().getAttribute("aria-invalid")]).toEqual(["", SEVERAL, "true"])
    expect(screen.getByRole("alert").textContent).toBe(SEVERAL)
    await expectNoAxeViolations(container)
    // A last line break is no loss.
    await user.paste("ghp_1\r\n")
    expect([field().value, said(field())]).toEqual(["ghp_1", "Enter the password or token"])
    expect(screen.queryByRole("alert")).toBeNull()
  })

  test.each([
    ["the value typed before it is still there", "old-token"],
    ["the field may stay empty", ""],
  ])("a form is not sent while a pasted password was left out, though %s", async (_, before) => {
    const onSubmit = vi.fn()
    function Form() {
      const [password, setPassword] = useState(before)
      return (
        <FormDialog title="Sign in" description="Every pull on this host uses it." hidden={false} onCancel={() => {}} onSubmit={onSubmit}>
          <TextField id="user" label="User" value="acme" onChange={() => {}} />
          <TextField id="password" label="Password or token" secret value={password} onChange={setPassword} />
        </FormDialog>
      )
    }
    renderWithProviders(<Form />)
    const user = userEvent.setup()
    const review = () => user.click(screen.getByRole("button", { name: "Review change" }))
    await user.tripleClick(field())
    await user.paste("new-\ntoken")
    await review()
    expect(document.activeElement).toBe(field())
    expect([field().value, said(field())]).toEqual([before, SEVERAL])
    await user.click(screen.getByLabelText("User"))
    await user.keyboard("{Enter}")
    expect(document.activeElement).toBe(field())
    expect(onSubmit).not.toHaveBeenCalled()
    await user.tripleClick(field())
    await user.paste("new-token")
    await review()
    expect(field().value).toBe("new-token")
    expect(onSubmit).toHaveBeenCalledOnce()
  })

  test.each(["{Backspace}", "{Delete}"])("after a text was left out, %s in the empty field says that it stays empty", async (key) => {
    renderWithProviders(<Field secret />)
    const user = userEvent.setup()
    await user.click(field())
    await user.paste("one\ntwo")
    expect(field().dataset.leftOut).toBe("true")
    await user.keyboard(key)
    expect([field().dataset.leftOut, said(field()), field().getAttribute("aria-invalid")]).toEqual([undefined, "Never shown again after you save.", "false"])
    await user.paste("old")
    await user.paste("one\ntwo")
    await user.keyboard("{Home}{Backspace}")
    expect([field().value, field().dataset.leftOut]).toEqual(["old", "true"])
  })

  test("a text dropped on a secret is held to the same", () => {
    renderWithProviders(<Field secret />)
    const drop = createEvent.drop(field(), { dataTransfer: { getData: () => "one\ntwo" } })
    fireEvent(field(), drop)
    expect([drop.defaultPrevented, said(field())]).toEqual([true, SEVERAL])
  })

  test("a field that shows what it holds takes any text", async () => {
    renderWithProviders(<Field />)
    const user = userEvent.setup()
    await user.click(field())
    await user.paste("one\ntwo")
    expect([field().value, said(field())]).toEqual(["onetwo", "Never shown again after you save."])
  })
})

describe("Picker", () => {
  test("an option with a reason says it and cannot be chosen", async () => {
    const onChange = vi.fn()
    renderWithProviders(<Picker id="host" label="Host" value="h1" options={[["h1", "web-1"], ["h2", "web-2"], ["h3", "web-3", "Offline"]]} onChange={onChange} />)
    const user = userEvent.setup()
    const trigger = screen.getByRole("combobox", { name: "Host" })
    await user.click(trigger)
    const offline = await screen.findByRole("option", { name: "web-3: Offline" })
    expect(offline.getAttribute("aria-disabled")).toBe("true")
    expect(screen.getByRole("option", { name: "web-2" }).getAttribute("aria-disabled")).toBeNull()
    await user.click(offline)
    expect(onChange).not.toHaveBeenCalled()
    await user.click(screen.getByRole("option", { name: "web-2" }))
    expect(onChange).toHaveBeenCalledExactlyOnceWith("h2")
  })

  test("the host that was chosen says why it no longer can be", async () => {
    renderWithProviders(<Picker id="host" label="Host" value="h3" options={[["h1", "web-1"], ["h3", "web-3", "Offline"]]} onChange={() => {}} />)
    await waitFor(() => expect(screen.getByRole("combobox", { name: "Host" }).textContent).toBe("web-3: Offline"))
  })
})

describe("CheckField", () => {
  const check = (props: Partial<CheckFieldProps>) => <CheckField id="proxied" label="Send traffic through Cloudflare" checked onChange={() => {}} {...props} />
  const box = () => screen.getByRole("checkbox", { name: "Send traffic through Cloudflare" })

  test("shows its refusal in place of its note", async () => {
    const note = <><p>HTTP and HTTPS only.</p><p>Hides the server address.</p></>
    const { container, rerender } = renderWithProviders(check({ note }))
    expect([said(box()), box().getAttribute("aria-invalid")]).toEqual(["HTTP and HTTPS only.Hides the server address.", "false"])
    await expectNoAxeViolations(container)
    rerender(check({ note, error: "Cloudflare cannot proxy 10.0.0.5" }))
    expect([said(box()), box().getAttribute("aria-invalid")]).toEqual(["Cloudflare cannot proxy 10.0.0.5", "true"])
    expect(screen.queryByText("HTTP and HTTPS only.")).toBeNull()
    await expectNoAxeViolations(container)
  })

  test("needs no note, and holds below it what it opens", async () => {
    const { container, rerender } = renderWithProviders(check({}))
    expect(said(box())).toBeNull()
    rerender(check({ note: false }))
    expect(said(box())).toBeNull()
    rerender(check({ children: <TextField id="names" label="Device names end in" value="" onChange={() => {}} /> }))
    expect(box().compareDocumentPosition(screen.getByLabelText("Device names end in")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    await expectNoAxeViolations(container)
  })
})

test("a name too long for a phone wraps, in a label as in a note and an error", () => {
  const name = `${"shopfront".repeat(7)}.example.com`
  const field = { label: name, value: "", onChange: () => {} }
  const check = { label: name, checked: false, onChange: () => {} }
  renderWithProviders(
    <>
      <TextField id="t1" {...field} note={name} />
      <TextField id="t2" {...field} error={name} />
      <Picker id="p1" {...field} options={[]} error={name} />
      <CheckField id="c1" {...check} note={name} />
      <CheckField id="c2" {...check} error={name} />
    </>,
  )
  const texts = screen.getAllByText(name)
  expect(texts).toHaveLength(10)
  expect(texts.filter((e) => !e.classList.contains("wrap-anywhere")).map((e) => e.id || e.getAttribute("for"))).toEqual([])
})
