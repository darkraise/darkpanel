import { act, cleanup, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Route, Routes } from "react-router"
import { afterEach, describe, expect, test, vi } from "vitest"
import type { Change, Scope } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import DockerRoutes from "@/modules/docker/routes"
import * as fx from "@/modules/m12-fixtures"
import { ChangePage } from "@/pages/change"
import { makeHost, memberSession, renderWithProviders, stubFetch } from "@/test/utils"
import { App } from "@/app"
import { dockerOf } from "../../e2e/fixtures"

const signedOut = {
  status: 401,
  body: { type: "about:blank", title: "Authentication required", status: 401, detail: "log in first", code: "auth.required" },
}

const WARNING = ["Whoever writes a stack or Compose file for this host can run every image it can read.", "That includes untrusted Git stacks.", "Use an account or token that reads only what this host needs."]
const OWN_CODE = "Darkpanel asks for your own sign-in code first, not the registry's."
const FAILED_READ = ["Couldn't load the registry sign-ins: The controller is busy; try again", "Retry"]
const { registry: LONG_REGISTRY, user: LONG_USER } = fx.signInsWorst[0]!

// The states of each board, and what each has to say.
const STATES: Record<string, Record<string, string[]>> = {
  tab: {
    "Tab: a sign-in in every state": [
      "Docker Hubdocker.io",
      "Accepted40 min ago",
      "Not checkedThis registry takes any password, or did not say whether it looks at them.A wrong one shows only at a pull.Update checks may not work here.",
      "Refused40 min agoNot used while refused.A check asks again, every 15 minutes at most.",
      "UnreadableDarkpanel cannot read the stored password.Sign in again.",
    ],
    "Tab: no sign-ins": ["No registry sign-ins", "Public images need none. Sign in to pull private images on this host."],
    "Tab: loading": ["Loading the registry sign-ins"],
    "Tab: the read failed": FAILED_READ,
    "Tab: a later read failed": [...FAILED_READ, "Docker Hub"],
    "Tab: an agent that is too old": ["Agent too old", "Update the agent on this host to use registry sign-ins."],
    "Tab: the worst case": [LONG_REGISTRY, LONG_USER],
    "Tab: a viewer, who has no such tab": ["Not found, or private", "Unknown: registry sign-in refused", "Unknown: registry sign-in lacks accessor there is no such image"],
  },
  form: {
    "Form: empty": ["Sign in to a registry", "Every pull and update check on this host uses it.", "What stands before the image's first slash; docker.io for Docker Hub", "Never shown again after you save.", ...WARNING, OWN_CODE],
    "Form: empty fields refused": ["Name the registry", "Enter the user", "Enter the password or token"],
    "Form: Docker Hub": ["The password is sent to Docker Hub.", "The token needs Repo Read-only: the default reads public images only.", ...WARNING, "Docker Hub counts the pulls and checks of all hosts with this account together."],
    "Form: a name that looks like another": ["Did you mean ghcr.io? The password is sent to ghrc.io.", "Did you mean ghcr.io? The password is sent to ghcr.io.packages-cdn.example."],
    "Form: opened from Sign in": ["ghcr.io gives acme/shop-web:3.2 only to a signed-in account, or has no such image. Whoever writes the repository of stack shop chose this image and its registry.", "The password is sent to ghcr.io.", "Use a classic token with the scope read:packages."],
    "Form: opened from Sign in, a registry that nobody knows": ["ghcr.io.packages-cdn.example gives acme/shop-web:3.2 only to a signed-in account", "Enter the registry below only if you know whose it is.", "What stands before the image's first slash"],
    "Form: opened from Sign in again": ["Replace the sign-in to registry.gitlab.com", "registry.gitlab.com no longer accepts the stored sign-in.", "gitlab+deploy-token-17", "The token needs the scope read_registry."],
    "Form: opened from Replace the sign-in": ["Replace the sign-in to Docker Hub", "The stored sign-in may not read acme/billing:2.1, or there is no such image. Whoever writes the repository of stack billing chose this image and its registry.", "Registrydocker.io", "acmebot"],
    "Form: a password that does not last": ["This password lasts 12 hours and is not renewed.", "This token lasts 60 minutes and is not renewed."],
    "Form: the registry is asked": ["Asking ghcr.io, up to 15 s", "Asking harbor.example.com, up to 30 s"],
    "Form: a wrong password": [fx.signInRefusals.password.detail, "ghcr.io", "acme-bot"],
    "Form: no such registry": [fx.signInRefusals.noAddress.detail],
    "Form: refused by a proxy": [fx.signInRefusals.proxy.detail],
    "Form: an untrusted certificate": [fx.signInRefusals.certificate.detail],
    "Form: something on the host stands in the way": [fx.signInRefusals.directory.detail],
    "Form: what else is said of a registry": ["noAnswer", "slow", "busy", "limited", "lockedOut", "certificateHub", "plainHttp", "unknown", "noRegistry", "odd", "full", "web", "noHost", "misspelt"].map((r) => fx.signInRefusals[r as keyof typeof fx.signInRefusals].detail),
    "Form: every field refused": fx.signInRefusals.fields.errors.map((e) => e.message),
    "Form: several lines pasted": ["ghcr.io", "acme-bot"],
    "Form: replace": ["Replace the sign-in to ghcr.io", "Registryghcr.io", "acme-bot", ...WARNING, OWN_CODE],
    "Form: the worst case": [LONG_USER, fx.signInRefusals.worst.detail],
    "Review: the first sign-in of a host": ["Sign in to ghcr.io"],
    "Review: a sign-in that replaces another": ["Sign in to Docker Hub"],
    "Review: a sign-in that is not checked": ["Sign in to harbor.example.com", "Sign in to registry.internal.example:5000"],
    "Review: the registry is asked once more": ["Sign in to ghcr.io"],
    "Review: a removal": ["Remove the sign-in to ghcr.io", "Type ghcr.io to confirm"],
    "Review: the worst case": [`Sign in to ${LONG_REGISTRY}`],
    "Review: words that pass by": ["Signed in to ghcr.io", "Sign-in to harbor.example.com stored, not checked", "Sign-in to ghcr.io removed"],
  },
  offer: {
    "Offer: containers": ["Unknown: registry sign-in lacks accessor there is no such imageReplace the sign-in to Docker Hub", "Asked again at"],
    "Offer: projects": ["Docker Hub: registry sign-in lacks accessor there is no such imageReplace the sign-in to Docker Hub", "Asked again at"],
    "Offer: containers, right after a sign-in to ghcr.io": ["Not found, or privateChecking again", "CurrentChecking again", "Asked again at"],
    "Offer: projects, right after a sign-in to ghcr.io": ["ghcr.io: not found, or privateChecking again", "Asked again at"],
    "Offer: containers, an operator": ["Unknown: registry sign-in lacks accessor there is no such image"],
    "Offer: projects, an operator": ["Docker Hub: registry sign-in lacks accessor there is no such image"],
    "Offer: 200 containers": [fx.imagesRefusedWorst.containers[199]!.name],
    "Offer: projects with the longest names": [`${LONG_REGISTRY}: not found, or private`],
  },
  help: {
    "Help: a failed deploy, an admin": ["Registry sign-ins"],
    "Help: a failed deploy, an operator": [fx.refusedDeploys.default.error!.message],
    "Help: a failed deploy, the Docker module off": [fx.refusedDeploys.moduleOff.error!.message],
  },
}

async function open(board: string) {
  // The states tell times that count from this one, as the camera's clock does.
  vi.useFakeTimers({ now: Date.parse(fx.m12Now), toFake: ["Date"] })
  stubFetch({ "GET /api/v1/auth/session": signedOut })
  renderWithProviders(<App />, { path: `/__boards/registry?board=${board}` })
  // The boards chunk loads lazily, which takes seconds on a slow CI runner.
  const states = await screen.findAllByRole("region", { name: /^(Tab|Form|Review|Offer|Help): / }, { timeout: 10_000 })
  return Object.fromEntries(states.map((s) => [within(s).getAllByRole("heading", { level: 2 })[0]!.textContent, s]))
}

// wordsOf is all that a state says: its text, the names that only a screen reader
// reads out, and what stands in its fields.
const wordsOf = (state: HTMLElement) =>
  [state.textContent, ...[...state.querySelectorAll("[aria-label]")].map((el) => el.getAttribute("aria-label")), ...[...state.querySelectorAll("input")].map((el) => el.value)].join("\n")

const names = (state: HTMLElement, role: string, name?: RegExp) => within(state).queryAllByRole(role, { name }).map((el) => el.getAttribute("aria-label") ?? el.textContent)
const OFFER = /sign[ -]in .*to /i

// textOf is what a dialog says. The words of the kit's close button and of the live
// region stand on no board.
function textOf(dialog: HTMLElement): string {
  const copy = dialog.cloneNode(true) as HTMLElement
  for (const el of copy.querySelectorAll("[aria-label='Change progress'], button:has(> .sr-only)")) el.remove()
  return copy.textContent
}

describe("the boards of the registry sign-ins", () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  test.each(Object.entries(STATES))("%s shows every state, and each says what it has to", async (board, states) => {
    const shown = await open(board)
    expect(Object.keys(shown)).toEqual(Object.keys(states))
    for (const [state, words] of Object.entries(states)) for (const part of words) expect(wordsOf(shown[state]!), state).toContain(part)
  }, 20_000)

  test("only an admin has the tab Registries, and it is the last of six", async () => {
    const tabs = await open("tab")
    const strip = (state: string) => within(within(tabs[state]!).getByRole("tablist", { name: "Docker" })).getAllByRole("tab").map((t) => [t.textContent, t.getAttribute("aria-selected")])
    const five = ["Containers", "Images", "Networks", "Volumes", "Projects"]
    expect(strip("Tab: a sign-in in every state")).toEqual([...five.map((t) => [t, "false"]), ["Registries", "true"]])
    expect(strip("Tab: a viewer, who has no such tab")).toEqual(five.map((t, i) => [t, String(i === 0)]))
    expect(names(tabs["Tab: a viewer, who has no such tab"]!, "button", OFFER)).toEqual([])
  }, 20_000)

  test("the button to sign in is there once the list was read, and not with an old agent", async () => {
    const tabs = await open("tab")
    const having = Object.entries(tabs).filter(([, state]) => within(state).queryAllByRole("button", { name: "Sign in to a registry" }).length === 1).map(([state]) => state)
    expect(having).toEqual(["Tab: a sign-in in every state", "Tab: no sign-ins", "Tab: a later read failed", "Tab: the worst case"])
    expect(names(tabs["Tab: an agent that is too old"]!, "button")).toEqual([])
  }, 20_000)

  test("an admin is offered the sign-in to a registry that keeps an image back, and an operator is not", async () => {
    const offers = await open("offer")
    // An image that is not found may be built here, so its tip and not a button offers the sign-in.
    const refused = ["Replace the sign-in to Docker Hub", "Sign in again to registry.gitlab.com"]
    for (const [list, waiting] of [["containers", 3], ["projects", 1]] as const) {
      const of = (state: string) => [...new Set(names(offers[`Offer: ${list}${state}`]!, "button", OFFER))].sort()
      expect(of(""), list).toEqual(refused)
      // The images of ghcr.io wait for the check that the sign-in has made due.
      expect(of(", right after a sign-in to ghcr.io"), list).toEqual(refused)
      const again = (state: string) => within(offers[`Offer: ${list}${state}`]!).queryAllByText("Checking again").length
      expect([again(""), again(", right after a sign-in to ghcr.io")], list).toEqual([0, waiting])
      expect(of(", an operator"), list).toEqual([])
      expect(names(offers[`Offer: ${list}, an operator`]!, "button"), list).toContain("Check now")
    }
  }, 20_000)

  test("a project says which registry keeps its images back, once for each", async () => {
    const { "Offer: projects": projects } = await open("offer")
    const pills = (name: string) => [...within(projects!).getByRole("status", { name: `Image updates of ${name}` }).querySelectorAll(".dr-badge")].map((b) => b.textContent)
    expect(pills("shop")).toEqual(["ghcr.io: not found, or private", "registry.gitlab.com: registry sign-in refused"])
    expect(pills("billing")).toEqual(["Docker Hub: registry sign-in lacks access"])
    expect(pills("monitoring")).toEqual(["Unknown: rate limited"])
  }, 20_000)

  test.each([["admin", ""], ["operate", ", an operator"]] as const)("both lists are drawn as the pages show them to one with %s", async (hostScope, state) => {
    const offers = await open("offer")
    const of = (list: Element) => [...list.querySelectorAll("tbody tr, li")].map((el) => el.textContent)
    const drawn = [within(offers[`Offer: containers${state}`]!).getByRole("table"), within(offers[`Offer: projects${state}`]!).getByRole("list", { name: "Compose projects" })].map(of)
    cleanup()
    const { containers, projects } = dockerOf(fx.imagesRefused)
    stubFetch({
      "GET /api/v1/hosts/h1/resources/docker/containers": { body: { containers } },
      "GET /api/v1/hosts/h1/resources/docker/projects": { body: { projects } },
      "POST /api/v1/hosts/h1/actions/docker.images.updates/v1/read": { body: { output: fx.imagesRefused } },
    })
    renderWithProviders(
      <Routes>
        <Route path="/hosts/:hostId/docker/*" element={<DockerRoutes hostId="h1" />} />
      </Routes>,
      { path: "/hosts/h1/docker", hostScope },
    )
    await screen.findByText("Unknown: rate limited")
    const shown = [of(screen.getByRole("table", { name: "Docker containers" }))]
    await userEvent.click(screen.getByRole("tab", { name: "Projects" }))
    shown.push(of(await screen.findByRole("list", { name: "Compose projects" })))
    expect(drawn).toEqual(shown)
  }, 20_000)

  test("the longest names are cut, and stand whole in the title", async () => {
    const { "Tab: the worst case": tab } = await open("tab")
    expect(within(tab!).getAllByRole("row")).toHaveLength(21)
    for (const { registry, user } of fx.signInsWorst) for (const name of [registry, user]) expect(within(tab!).getAllByTitle(name)[0]!.className).toContain("line-clamp-2")
  }, 20_000)

  test("a review is drawn as the change dialog shows it", async () => {
    const boards = await open("form")
    const drawn = Object.fromEntries(Object.entries(boards).filter(([state]) => state.startsWith("Review: ")).slice(0, -1).map(([state, el]) => [state, within(el).getAllByRole("group").map(textOf)]))
    cleanup()
    const shown = async (title: string, plan: keyof typeof fx.registryPlans) => {
      const { action: name, version, hostId } = fx.registryPlans[plan]
      const { client, unmount } = renderWithProviders(<ChangeDialog open onOpenChange={vi.fn()} title={title} target={{ name, version, hostId: hostId! }} plan={fx.registryPlans[plan]} />)
      act(() => client.setQueryData(["hosts"], { hosts: [makeHost({ id: hostId! })] }))
      await screen.findByText("On host web-1")
      const text = textOf(screen.getByRole("dialog"))
      unmount()
      return text
    }
    expect(drawn).toEqual({
      "Review: the first sign-in of a host": [await shown("Sign in to ghcr.io", "first")],
      "Review: a sign-in that replaces another": [await shown("Sign in to Docker Hub", "replace")],
      "Review: a sign-in that is not checked": [await shown("Sign in to harbor.example.com", "unchecked"), await shown("Sign in to registry.internal.example:5000", "silent")],
      "Review: the registry is asked once more": [await shown("Sign in to ghcr.io", "first")],
      "Review: a removal": [await shown("Remove the sign-in to ghcr.io", "signOut")],
      "Review: the worst case": [await shown(`Sign in to ${LONG_REGISTRY}`, "worst")],
    })
  }, 20_000)

  test("a refused deploy is drawn as the change dialog shows it, and leads an admin on", async () => {
    const boards = await open("help")
    const dialogs = Object.entries(boards).map(([state, el]) => [state, textOf(within(el).getByRole("group", { name: "Deploy shop at 7786453" })), within(el).queryAllByRole("link", { name: "Registry sign-ins" }).length])
    cleanup()
    const shown = async (change: Change, scope: Scope, enabled: boolean) => {
      const path = `/api/v1/hosts/${change.hostId}/actions/${change.action}/v1`
      const docker = { id: "docker", version: 1, enabled, available: true, reason: null, checkedAt: null }
      const calls = stubFetch({
        [`POST ${path}/apply`]: { body: change },
        [`GET /api/v1/changes/${change.id}`]: { body: change },
        "POST /api/v1/actions/core.host.list/v1/read": { body: { output: { hosts: [makeHost({ id: change.hostId!, scope, modules: [docker] })] } } },
      })
      const { unmount } = renderWithProviders(
        <ChangeDialog open onOpenChange={vi.fn()} title="Deploy shop at 7786453" target={{ name: change.action, version: 1, hostId: change.hostId! }} plan={{ ...fx.registryPlans.first, action: change.action }} />,
        { session: memberSession() },
      )
      const dialog = screen.getByRole("dialog")
      await userEvent.click(within(dialog).getByRole("button", { name: "Apply" }))
      await within(dialog).findByRole("alert")
      await waitFor(() => expect(calls.some((c) => c.path.includes("core.host.list"))).toBe(true))
      if (scope === "admin" && enabled) await within(dialog).findByRole("link", { name: "Registry sign-ins" })
      else await act(() => new Promise((done) => setTimeout(done, 20)))
      const text = textOf(dialog)
      unmount()
      return text
    }
    const { default: asks, moduleOff } = fx.refusedDeploys
    expect(dialogs).toEqual([
      ["Help: a failed deploy, an admin", await shown(asks, "admin", true), 2],
      ["Help: a failed deploy, an operator", await shown(asks, "operate", true), 0],
      ["Help: a failed deploy, the Docker module off", await shown(moduleOff, "admin", false), 0],
    ])
  }, 20_000)

  test("the page of a refused deploy is drawn as it is, down to its error", async () => {
    const { "Help: a failed deploy, an operator": state } = await open("help")
    const drawn = within(state!).getByText("the change's page").nextElementSibling!.textContent
    cleanup()
    const { default: change } = fx.refusedDeploys
    stubFetch({ [`GET /api/v1/changes/${change.id}`]: { body: change }, [`GET /api/v1/changes/${change.id}/effects`]: { body: { effects: [] } } })
    const { container } = renderWithProviders(
      <Routes>
        <Route path="/changes/:changeId" element={<ChangePage />} />
      </Routes>,
      { path: `/changes/${change.id}` },
    )
    await screen.findByRole("alert")
    await screen.findByRole("heading", { level: 1, name: "Deploy a stack" })
    expect(drawn).toContain(change.error!.message)
    expect(container.textContent.slice(0, drawn.length)).toBe(drawn)
  }, 20_000)
})
