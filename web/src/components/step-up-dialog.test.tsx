import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { useEffect, useState } from "react"
import { Link, Route, Routes } from "react-router"
import { afterEach, describe, expect, test, vi } from "vitest"
import { Button } from "darkraise-ui/components/button"
import { changeQueryKey, HOSTS_QUERY_KEY, planAction, undoChange } from "@/api/client"
import { changeFile, uploadFile } from "@/modules/console/files"
import { expectNoAxeViolations, focusedName } from "@/test/a11y"
import { makeChange, makeHost, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { StepUpScope, useStepUp } from "./step-up-dialog"

const STEP_UP = "POST /api/v1/auth/step-up"
const REASON = "Opening a terminal needs your authenticator code"

function problem(status: number, code: string, detail: string, headers: Record<string, string> = {}): StubResponse {
  return { status, body: { type: "about:blank", title: "", status, detail, code }, headers }
}

// Trigger opens the shared dialog from a button, as a page does, and shows
// how the step-up ended.
function Trigger({ submit }: { submit?: (code: string) => Promise<void> }) {
  const { stepUp } = useStepUp()
  return (
    <>
      <Button
        onClick={() => {
          void stepUp(REASON, submit).then((ok) => {
            document.body.dataset.stepUp = ok ? "verified" : "cancelled"
          })
        }}
      >
        Open terminal
      </Button>
    </>
  )
}

async function open(submit?: (code: string) => Promise<void>) {
  const user = userEvent.setup()
  renderWithProviders(<Trigger submit={submit} />)
  await user.click(screen.getByRole("button", { name: "Open terminal" }))
  const dialog = await screen.findByRole("dialog")
  return { user, dialog }
}

afterEach(() => {
  delete document.body.dataset.stepUp
  vi.unstubAllGlobals()
})

describe("StepUpDialog", () => {
  test("opens with focus and submits on Enter", async () => {
    const calls = stubFetch({ [STEP_UP]: { status: 204 } })
    const { user, dialog } = await open()
    expect(within(dialog).getByText(REASON)).toBeTruthy()
    expect(within(dialog).getByRole("button", { name: "Verify" })).toBeTruthy()
    await waitFor(() => expect(focusedName()).toBe("Authenticator code"))
    await user.keyboard("123456{Enter}")
    await waitFor(() => expect(document.body.dataset.stepUp).toBe("verified"))
    expect(calls.filter((c) => c.path === "/api/v1/auth/step-up").map((c) => c.body)).toEqual([{ code: "123456" }])
    expect(screen.queryByRole("dialog")).toBeNull()
  })

  test.each([
    ["a wrong code", problem(401, "auth.invalid_credentials", "wrong authenticator code"), "That code didn't work"],
    ["a code of the step already used", problem(409, "auth.step_up_wait", "Wait for the next code"), "Wait for the next code"],
    ["the rate limit", problem(429, "auth.rate_limited", "too many", { "Retry-After": "30" }), "Too many attempts; try again in 30 s"],
  ])("shows each error: %s", async (_name, answer, text) => {
    stubFetch({ [STEP_UP]: answer })
    const { user, dialog } = await open()
    await user.keyboard("654321{Enter}")
    expect(await within(dialog).findByText(text)).toBeTruthy()
    expect(focusedName()).toBe("Authenticator code")
    expect(document.body.dataset.stepUp).toBeUndefined()
    await expectNoAxeViolations(dialog)
  })

  test("shows each error: no confirmed authenticator replaces the field", async () => {
    stubFetch({ [STEP_UP]: problem(403, "auth.step_up_unavailable", "Set up an authenticator to use the console and jobs") })
    const { user, dialog } = await open()
    await user.keyboard("654321{Enter}")
    expect(await within(dialog).findByText("Set up an authenticator to use the console and jobs")).toBeTruthy()
    expect(within(dialog).queryByLabelText("Authenticator code")).toBeNull()
    expect(within(dialog).queryByRole("button", { name: "Verify" })).toBeNull()
    await expectNoAxeViolations(dialog)
  })

  test("shows each error: Escape closes and returns focus to the trigger", async () => {
    const calls = stubFetch({})
    const { user, dialog } = await open()
    await expectNoAxeViolations(dialog)
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    await waitFor(() => expect(focusedName()).toBe("Open terminal"))
    await waitFor(() => expect(document.body.dataset.stepUp).toBe("cancelled"))
    expect(calls).toEqual([])
  })

  test("a caller's submit receives the code in place of the step-up endpoint", async () => {
    const calls = stubFetch({})
    const submit = vi.fn<(code: string) => Promise<void>>().mockResolvedValue(undefined)
    const { user } = await open(submit)
    await user.keyboard("111222{Enter}")
    await waitFor(() => expect(document.body.dataset.stepUp).toBe("verified"))
    expect(submit).toHaveBeenCalledExactlyOnceWith("111222")
    expect(calls).toEqual([])
  })
})

const REFUSED = problem(403, "auth.step_up_required", "enter an authenticator code to continue")
const CODE = "Authenticator code"

test("a page is told while a request it sent waits for a code", async () => {
  let elevated = false
  let answer: (r: StubResponse) => void = () => {}
  stubFetch({
    [STEP_UP]: () => {
      elevated = true
      return { status: 204 }
    },
    "POST /api/v1/actions/docker.registry.login/v1/plan": () => (elevated ? new Promise((resolve) => (answer = resolve)) : REFUSED),
  })
  function Form() {
    const { asking } = useStepUp()
    const [sent, setSent] = useState(false)
    const send = () => {
      setSent(true)
      void planAction("docker.registry.login", 1, {}).catch(() => {}).finally(() => setSent(false))
    }
    return (
      <>
        <Button onClick={send}>Review change</Button>
        <p>{asking ? "Waits for a code" : sent ? "Asking ghcr.io" : "Nothing sent"}</p>
      </>
    )
  }
  renderWithProviders(<Form />)
  const user = userEvent.setup()
  await user.click(screen.getByRole("button", { name: "Review change" }))
  expect(await screen.findByText("Waits for a code")).toBeTruthy()
  await user.keyboard("{Escape}")
  expect(await screen.findByText("Nothing sent")).toBeTruthy()
  await user.click(screen.getByRole("button", { name: "Review change" }))
  expect(await screen.findByText("Waits for a code")).toBeTruthy()
  await user.keyboard("123456{Enter}")
  expect(await screen.findByText("Asking ghcr.io")).toBeTruthy()
  await act(async () => answer({ body: {} }))
  expect(await screen.findByText("Nothing sent")).toBeTruthy()
})

describe("the question of a page that is left", () => {
  const DELETE = "POST /api/v1/hosts/h1/files/delete"
  const RESTORE = "POST /api/v1/hosts/h2/actions/backups.restore.inplace/v1/plan"

  // Terminal asks for a code as soon as it is there.
  function Terminal() {
    const { stepUp } = useStepUp()
    useEffect(() => void stepUp(REASON), [stepUp])
    return null
  }

  // setup renders every address with two buttons that each send a request, and
  // one with a terminal; ended says how the requests ended.
  function setup(routes: Record<string, StubHandler>) {
    let elevated = false
    const calls = stubFetch({
      [STEP_UP]: () => {
        elevated = true
        return { status: 204 }
      },
      [DELETE]: () => (elevated ? { status: 204 } : REFUSED),
      [RESTORE]: () => (elevated ? { body: { planId: "p1" } } : REFUSED),
      ...routes,
    })
    const ended: string[] = []
    function Pages() {
      const send = (name: string, request: () => Promise<unknown>) => void request().then(() => ended.push(`${name} done`), (err: Error) => ended.push(`${name}: ${err.message}`))
      return (
        <>
          <StepUpScope />
          {["/hosts/h1/console?path=/etc", "/hosts/h2/backups", "/hosts/h2/console"].map((to) => (
            <Link key={to} to={to}>
              {to}
            </Link>
          ))}
          <Button onClick={() => send("delete", () => changeFile("h1", "delete", { path: "/data.txt" }))}>Delete</Button>
          <Button onClick={() => send("restore", () => planAction("backups.restore.inplace", 1, {}, "h2"))}>Restore</Button>
          <Routes>
            <Route path="/hosts/h2/console" element={<Terminal />} />
            <Route path="*" element={null} />
          </Routes>
        </>
      )
    }
    const { client } = renderWithProviders(<Pages />, { path: "/hosts/h1/console" })
    client.setQueryData(HOSTS_QUERY_KEY, { hosts: [makeHost(), makeHost({ id: "h2", name: "db-2" })] })
    const sent = () => calls.map((c) => c.path.replace("/api/v1/", ""))
    // The dialog keeps the pointer from the page behind it, but not the browser's
    // Back button.
    const go = (to: string) => act(() => screen.getByText(to).click())
    return { user: userEvent.setup(), go, ended, sent }
  }

  test("goes with it, and the code typed next is for the next page alone", async () => {
    const { user, go, ended, sent } = setup({})
    await user.click(screen.getByRole("button", { name: "Delete" }))
    const first = await screen.findByRole("dialog")
    expect(within(first).getByText("console.file.delete on web-1")).toBeTruthy()
    go("/hosts/h2/backups")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    await waitFor(() => expect(ended).toEqual(["delete: enter an authenticator code to continue"]))
    await user.click(screen.getByRole("button", { name: "Restore" }))
    expect(within(await screen.findByRole("dialog")).getByText("backups.restore.inplace on db-2")).toBeTruthy()
    await user.keyboard("123456{Enter}")
    await waitFor(() => expect(ended).toHaveLength(2))
    expect(sent()).toEqual(["hosts/h1/files/delete", "hosts/h2/actions/backups.restore.inplace/v1/plan", "auth/step-up", "hosts/h2/actions/backups.restore.inplace/v1/plan"])
  })

  test("is not asked at all when the refusal comes after", async () => {
    let answer: (r: StubResponse) => void = () => {}
    const { user, go, ended, sent } = setup({ [DELETE]: () => new Promise((resolve) => (answer = resolve)) })
    await user.click(screen.getByRole("button", { name: "Delete" }))
    go("/hosts/h2/backups")
    await act(async () => answer(REFUSED))
    await waitFor(() => expect(ended).toHaveLength(1))
    expect(screen.queryByRole("dialog")).toBeNull()
    expect(sent()).toEqual(["hosts/h1/files/delete"])
  })

  test("carries nothing out when its code is accepted after, and leaves the focus where it is", async () => {
    let accept: (r: StubResponse) => void = () => {}
    const { user, go, ended, sent } = setup({ [STEP_UP]: () => new Promise((resolve) => (accept = resolve)) })
    await user.click(screen.getByRole("button", { name: "Delete" }))
    await screen.findByLabelText(CODE)
    await user.keyboard("123456{Enter}")
    go("/hosts/h2/backups")
    await waitFor(() => expect(ended).toHaveLength(1))
    await waitFor(() => expect(focusedName()).toBe("Delete"))
    screen.getByRole("button", { name: "Restore" }).focus()
    await act(async () => accept({ status: 204 }))
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
    expect(focusedName()).toBe("Restore")
    expect(sent()).toEqual(["hosts/h1/files/delete", "auth/step-up"])
  })

  test("gives way to the one the next page asks at once, whose field keeps the focus", async () => {
    const { user, go } = setup({})
    await user.click(screen.getByRole("button", { name: "Delete" }))
    await screen.findByText("console.file.delete on web-1")
    go("/hosts/h2/console")
    expect(within(await screen.findByRole("dialog")).getByText(REASON)).toBeTruthy()
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
    expect(focusedName()).toBe(CODE)
  })

  test("stays while only the query of the address changes, as in another folder", async () => {
    const { user, go, ended } = setup({})
    await user.click(screen.getByRole("button", { name: "Delete" }))
    await screen.findByLabelText(CODE)
    go("/hosts/h1/console?path=/etc")
    await user.keyboard("123456{Enter}")
    await waitFor(() => expect(ended).toEqual(["delete done"]))
  })
})

test.each<[string, string, () => Promise<unknown>]>([
  ["core.user.update", "POST /api/v1/actions/core.user.update/v1/plan", () => planAction("core.user.update", 1, {})],
  ["users.key.add on h9", "POST /api/v1/hosts/h9/actions/users.key.add/v1/plan", () => planAction("users.key.add", 1, {}, "h9")],
  // The read before an upload only asks for its code.
  ["console.file.upload on web-1", "GET /api/v1/hosts/h1/files/read", () => uploadFile("h1", "/etc", new File(["x"], "motd"), () => {}, new AbortController().signal)],
  ["undo of jobs.job.delete on web-1", "POST /api/v1/changes/c1/undo", () => undoChange("c1")],
])("names %s", async (what, route, send) => {
  stubFetch({ [route]: REFUSED })
  const { client } = renderWithProviders(<p>page</p>)
  client.setQueryData(HOSTS_QUERY_KEY, { hosts: [makeHost()] })
  client.setQueryData(changeQueryKey("c1"), makeChange("jobs.job.delete", null, { hostId: "h1" }))
  void send().catch(() => {})
  const dialog = await screen.findByRole("dialog", { description: `This action needs your authenticator code ${what}` })
  expect(within(dialog).getByText(what)).toBeTruthy()
  await expectNoAxeViolations(dialog)
})
