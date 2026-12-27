import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "darkraise-ui/components/sonner"
import { Route, Routes } from "react-router"
import { afterEach, describe, expect, test } from "vitest"
import type { Plan } from "@/api/types"
import { imagesCurrent, registryPlans, signInsDefault } from "@/modules/m12-fixtures"
import { makeChange, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import DockerRoutes from "./routes"
import { dockerKey, type RegistrySignIn } from "./types"

const HOST = "/api/v1/hosts/h1"
const LIST = `POST ${HOST}/actions/docker.registry.list/v1/read`
const UPDATES = `POST ${HOST}/actions/docker.images.updates/v1/read`
const ok = (output: unknown): StubResponse => ({ body: { output } })
const refusal = (status: number, code: string, detail: string): StubResponse => ({ status, body: { type: "about:blank", title: detail, status, detail, code } })
const signIn = (registry: string, over: Partial<RegistrySignIn> = {}): RegistrySignIn => ({ ...signInsDefault[0]!, registry, user: "acme-bot", ...over })

let ids = 0

// applied answers a plan and its change, which ends completed with output and does work
// on the host.
function applied(plan: Plan, output: object, work: () => void): Record<string, StubHandler> {
  const path = `${HOST}/actions/${plan.action}/v1`
  const change = makeChange(plan.action, output, { id: `r${++ids}`, hostId: "h1" })
  return {
    [`POST ${path}/plan`]: { body: { ...plan, hostId: "h1" } },
    [`POST ${path}/apply`]: () => {
      work()
      return { body: change }
    },
    [`GET /api/v1/changes/${change.id}`]: { body: change },
  }
}

function setup(routes: Record<string, StubHandler>) {
  const calls = stubFetch({
    [`GET ${HOST}/resources/docker/containers`]: { body: { containers: [] } },
    [`GET ${HOST}/modules/docker/availability`]: { body: { module: "docker", available: true, reason: null, actions: [] } },
    [UPDATES]: ok(imagesCurrent),
    ...routes,
  })
  const { client } = renderWithProviders(
    <>
      <Routes>
        <Route path="/hosts/:hostId/docker/*" element={<DockerRoutes hostId="h1" />} />
      </Routes>
      <Toaster />
    </>,
    { path: "/hosts/h1/docker?tab=registries" },
  )
  return { client, user: userEvent.setup(), reads: () => calls.filter((c) => c.path.includes("registry.list")).length }
}

const table = () => screen.findByRole("table", { name: "Registry sign-ins" })
const add = () => screen.findByRole("button", { name: "Sign in to a registry" })
const toasted = (text: string) => waitFor(() => expect([...document.querySelectorAll(".dr-toast-title")].map((t) => t.textContent)).toContain(text))

async function apply(user: ReturnType<typeof userEvent.setup>) {
  const button = await screen.findByRole("button", { name: /^(Apply|Remove)$/ })
  await waitFor(() => expect(button.hasAttribute("disabled")).toBe(false))
  await user.click(button)
}

afterEach(() => {
  act(() => void toast.dismiss())
})

describe("the tab Registries", () => {
  test("lists each sign-in with what its registry last answered", async () => {
    setup({ [LIST]: ok({ registries: signInsDefault }) })
    const rows = within(await table()).getAllByRole("row").slice(1)
    expect(rows.map((r) => r.querySelector(".dr-badge")!.textContent)).toEqual(["Accepted", "Not checked", "Accepted", "Refused", "Unreadable"])
    expect(within(rows[0]!).getAllByRole("button").map((b) => b.getAttribute("aria-label"))).toEqual(["Replace the sign-in to Docker Hub", "Remove the sign-in to Docker Hub"])
  })

  test.each([
    ["accepted", "ghcr.io", registryPlans.first, "Signed in to ghcr.io"],
    ["unchecked", "harbor.example.com", registryPlans.unchecked, "Sign-in to harbor.example.com stored, not checked"],
  ] as const)("a first sign-in that ends %s is told and listed, and the focus stays on the page", async (state, registry, plan, told) => {
    let stored: RegistrySignIn[] = []
    const { user } = setup({
      [LIST]: () => ok({ registries: stored }),
      ...applied(plan, { registry, user: "acme-bot", state, replaced: false }, () => (stored = [signIn(registry, { state })])),
    })
    expect(await screen.findByText("Public images need none. Sign in to pull private images on this host.")).toBeTruthy()
    await user.click(await add())
    await user.type(await screen.findByLabelText("Registry"), registry)
    await user.type(screen.getByLabelText("User"), "acme-bot")
    await user.type(screen.getByLabelText("Password or token"), "ghp_secret{Enter}")
    expect(await screen.findByRole("dialog", { name: `Sign in to ${registry}` })).toBeTruthy()
    await apply(user)
    await toasted(told)
    expect(within(await table()).getByText(registry)).toBeTruthy()
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    await waitFor(async () => expect(document.activeElement).toBe(await add()))
  })

  test("the review of a removal lists the containers and asks for the name, and its row goes", async () => {
    let stored = [signIn("ghcr.io")]
    const { user } = setup({ [LIST]: () => ok({ registries: stored }), ...applied(registryPlans.signOut, { registry: "ghcr.io", user: "acme-bot" }, () => (stored = [])) })
    await user.click(within(await table()).getByRole("button", { name: "Remove the sign-in to ghcr.io" }))
    const review = within(await screen.findByRole("dialog", { name: "Remove the sign-in to ghcr.io" }))
    expect((await review.findByLabelText("Planned changes")).textContent).toContain("containers made from images of ghcr.io: shop-web-1, shop-worker-1")
    expect(review.getByRole("button", { name: "Remove" }).hasAttribute("disabled")).toBe(true)
    await user.type(review.getByLabelText("Type ghcr.io to confirm"), "ghcr.io")
    await apply(user)
    await toasted("Sign-in to ghcr.io removed")
    await user.click(review.getAllByRole("button", { name: "Close" })[0]!)
    expect(await screen.findByText("No registry sign-ins")).toBeTruthy()
    await waitFor(async () => expect(document.activeElement).toBe(await add()))
  })

  test("an agent that is too old gets a hint and no button", async () => {
    setup({ [LIST]: refusal(409, "module.unavailable", "action docker.registry.list/v1 is unavailable on host h1: agent schema unknown") })
    expect(await screen.findByText("Update the agent on this host to use registry sign-ins.")).toBeTruthy()
    expect(within(screen.getByRole("tabpanel", { name: "Registries" })).queryAllByRole("button")).toEqual([])
  })

  test("the list is read again when the images name another refused sign-in, and only then", async () => {
    let updates = imagesCurrent
    const { client, reads } = setup({ [LIST]: ok({ registries: [signIn("ghcr.io")] }), [UPDATES]: () => ok(updates) })
    await table()
    const poll = () => act(() => client.invalidateQueries({ queryKey: dockerKey("h1", "updates") }))
    await poll()
    expect(reads()).toBe(1)
    updates = { ...imagesCurrent, refusedSignIns: ["ghcr.io"] }
    await poll()
    await waitFor(() => expect(reads()).toBe(2))
  })
})
