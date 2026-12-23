import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test, vi } from "vitest"
import type { Review } from "@/lib/reviews"
import { registryPlans, signInRefusals, type M12SignInRefusal } from "@/modules/m12-fixtures"
import { renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { NEW_SIGN_IN, type SignInTarget } from "./registries"
import { RegistryForm } from "./registry-form"

const PLAN = "POST /api/v1/hosts/h1/actions/docker.registry.login/v1/plan"
const problem = (status: number, { code, detail, errors }: Omit<M12SignInRefusal, "typed">): StubResponse => ({ status, body: { type: "about:blank", title: detail, status, detail, code, errors } })
const needsCode = problem(403, { code: "auth.step_up_required", detail: "enter an authenticator code to continue", errors: [] })

function setup(target: Partial<SignInTarget> = {}, routes: Record<string, StubHandler> = {}) {
  const calls = stubFetch({ [PLAN]: { body: registryPlans.first }, "POST /api/v1/auth/step-up": { status: 204 }, ...routes })
  const onReview = vi.fn<(review: Review) => void>()
  renderWithProviders(<RegistryForm hostId="h1" target={{ ...NEW_SIGN_IN, ...target }} hidden={false} onCancel={vi.fn()} onReview={onReview} />)
  const user = userEvent.setup()
  const fill = async (values: Record<string, string>) => {
    for (const [label, value] of Object.entries(values)) {
      await user.clear(screen.getByLabelText(label))
      await user.type(screen.getByLabelText(label), value)
    }
  }
  return { user, fill, onReview, review: () => user.click(screen.getByRole("button", { name: "Review change" })), planned: () => calls.filter((c) => c.path.endsWith("/plan")).map((c) => c.body) }
}

// said is what stands below a field.
const said = (label: string) => document.getElementById(screen.getByLabelText(label).getAttribute("aria-describedby") ?? "")?.textContent
const asking = () => screen.queryByText(/^Asking /)?.textContent
const FIELDS = { Registry: "ghcr.io", User: "acme-bot", "Password or token": "ghp_secret" }

describe("the form of a sign-in", () => {
  test("says who can run what the account can read, and whose code is asked for", () => {
    setup()
    expect(within(screen.getByRole("note")).getAllByText(/./).map((s) => s.textContent)).toEqual(
      expect.arrayContaining([
        "Whoever writes a stack or Compose file for this host can run every image it can read.",
        "That includes untrusted Git stacks.",
        "Use an account or token that reads only what this host needs.",
      ]),
    )
    expect(screen.getByText("Darkpanel asks for your own sign-in code first, not the registry's.")).toBeTruthy()
    expect(document.activeElement).toBe(screen.getByLabelText("Registry"))
  })

  test.each([
    ["docker.io", "The password is sent to Docker Hub.", "The token needs Repo Read-only: the default reads public images only."],
    ["ghcr.io", "The password is sent to ghcr.io.", "Use a classic token with the scope read:packages."],
    ["registry.gitlab.com", "The password is sent to registry.gitlab.com.", "The token needs the scope read_registry."],
    ["registry.example.com", "The password is sent to registry.example.com.", "Never shown again after you save."],
    ["ghrc.io", "Did you mean ghcr.io? The password is sent to ghrc.io.", "Never shown again after you save."],
    ["dockr.io", "Did you mean docker.io? The password is sent to dockr.io.", "Never shown again after you save."],
    ["registry", "What stands before the image's first slash; docker.io for Docker Hub", "Never shown again after you save."],
  ])("with %s it says where the password goes and what a token needs", async (typed, goes, token) => {
    const { fill } = setup()
    await fill({ Registry: typed })
    expect([said("Registry"), said("Password or token")]).toEqual([goes, token])
    expect(screen.queryByText(/^Docker Hub counts the pulls/) !== null).toBe(typed === "docker.io")
  })

  test.each([
    ["AWS", "1234.dkr.ecr.eu-central-1.amazonaws.com", "This password lasts 12 hours and is not renewed."],
    ["AWS", "ghcr.io", undefined],
    ["oauth2accesstoken", "europe-docker.pkg.dev", "This token lasts 60 minutes and is not renewed."],
  ])("the user %s at %s: %s", async (User, Registry, lasts) => {
    const { fill } = setup()
    await fill({ Registry, User })
    expect(said("User")).toBe(lasts)
  })

  test("an image's offer fills the registry in, says why, and leaves the focus in User", async () => {
    const why = "ghcr.io gives acme/app:1 only to a signed-in account, or has no such image."
    setup({ registry: "ghcr.io", why })
    expect(screen.getByText(why)).toBeTruthy()
    expect((screen.getByLabelText("Registry") as HTMLInputElement).value).toBe("ghcr.io")
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("User")))
  })

  test("a sign-in that is replaced has a fixed registry, and an error there belongs to the form", async () => {
    const { fill, review } = setup({ registry: "ghcr.io", user: "acme-bot", replace: true }, { [PLAN]: problem(409, signInRefusals.proxy) })
    expect(screen.getByRole("dialog", { name: "Replace the sign-in to ghcr.io" })).toBeTruthy()
    expect(screen.queryByLabelText("Registry")).toBeNull()
    expect((screen.getByLabelText("User") as HTMLInputElement).value).toBe("acme-bot")
    await fill({ "Password or token": "ghp_secret" })
    await review()
    expect((await screen.findByRole("alert")).textContent).toBe(signInRefusals.proxy.detail)
  })

  test("what is missing or cannot be a registry is said before anything is asked", async () => {
    const { fill, review, planned } = setup()
    await review()
    expect(Object.keys(FIELDS).map(said)).toEqual(["Name the registry", "Enter the user", "Enter the password or token"])
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Registry")))
    await fill({ ...FIELDS, Registry: "github.com" })
    await review()
    expect(said("Registry")).toBe(signInRefusals.web.detail)
    expect(planned()).toEqual([])
  })

  test("a refused password stands at its field, which has the focus, with everything typed", async () => {
    const { fill, review, onReview } = setup({}, { [PLAN]: problem(422, signInRefusals.password) })
    await fill(FIELDS)
    await review()
    await waitFor(() => expect(said("Password or token")).toBe(signInRefusals.password.errors[0]!.message))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Password or token")))
    expect(Object.keys(FIELDS).map((label) => (screen.getByLabelText(label) as HTMLInputElement).value)).toEqual(Object.values(FIELDS))
    expect(onReview).not.toHaveBeenCalled()
  })

  test("the registry is asked after the code, and the review gets no password", async () => {
    let answer: (r: StubResponse) => void = () => {}
    let elevated = false
    const { user, fill, review, onReview, planned } = setup({}, {
      [PLAN]: () => (elevated ? new Promise<StubResponse>((r) => (answer = r)) : needsCode),
      "POST /api/v1/auth/step-up": () => {
        elevated = true
        return { status: 204 }
      },
    })
    await fill({ ...FIELDS, Registry: "https://Harbor.example.com/", User: " acme-bot " })
    await review()
    await user.type(await screen.findByLabelText("Authenticator code"), "123456")
    expect(asking()).toBeUndefined()
    await user.click(screen.getByRole("button", { name: "Verify" }))
    await waitFor(() => expect(asking()).toBe("Asking harbor.example.com, up to 30 s"))
    expect(screen.getByRole("button", { name: "Review change" }).getAttribute("aria-busy")).toBe("true")
    expect(planned().pop()).toEqual({ input: { registry: "harbor.example.com", user: "acme-bot", password: "ghp_secret" } })
    answer({ body: registryPlans.unchecked })
    await waitFor(() => expect(onReview).toHaveBeenCalledOnce())
    expect(onReview.mock.calls[0]![0]).toMatchObject({ title: "Sign in to harbor.example.com", input: { registry: "harbor.example.com", user: "acme-bot" }, plan: registryPlans.unchecked })
    expect(JSON.stringify(onReview.mock.calls)).not.toContain("ghp_secret")
    expect(asking()).toBeUndefined()
  })

  test("a password that is changed while the registry is asked gets a plan of its own, and that alone a review", async () => {
    const answers: ((r: StubResponse) => void)[] = []
    const { fill, review, onReview, planned } = setup({}, { [PLAN]: () => new Promise<StubResponse>((r) => answers.push(r)) })
    const answer = (planId: string) => act(async () => answers[answers.length - 1]!({ body: { ...registryPlans.first, planId } }))
    await fill({ ...FIELDS, "Password or token": "ghp_writes" })
    await review()
    await waitFor(() => expect(asking()).toBe("Asking ghcr.io, up to 15 s"))
    await fill({ "Password or token": "ghp_reads" })
    expect(asking()).toBeUndefined()
    await answer("of-ghp_writes")
    expect(onReview).not.toHaveBeenCalled()
    await review()
    await waitFor(() => expect(answers).toHaveLength(2))
    await answer("of-ghp_reads")
    await waitFor(() => expect(onReview.mock.calls.map(([{ plan }]) => plan?.planId)).toEqual(["of-ghp_reads"]))
    expect(planned().map((body) => (body as { input: { password: string } }).input.password)).toEqual(["ghp_writes", "ghp_reads"])
  })

  test("a pasted password of several lines is left out, and the form is not sent", async () => {
    const { user, fill, review, planned } = setup()
    await fill({ Registry: "ghcr.io", User: "acme-bot" })
    await user.click(screen.getByLabelText("Password or token"))
    await user.paste("ghp_1\nghp_2")
    expect(said("Password or token")).toBe("The pasted text has several lines and was left out: a password is one line")
    await review()
    expect([(screen.getByLabelText("Password or token") as HTMLInputElement).value, planned()]).toEqual(["", []])
  })
})
