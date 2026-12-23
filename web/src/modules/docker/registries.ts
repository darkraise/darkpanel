import { getChange } from "@/api/client"
import type { Review } from "@/lib/reviews"
import { registryName } from "./registry-name"

export const SIGN_IN = "docker.registry.login"
const SIGN_OUT = "docker.registry.logout"

// SignInTarget is what the form of a sign-in starts from.
export interface SignInTarget {
  // Empty while it is still to be named.
  registry: string
  user: string
  // Whether it takes the place of the sign-in that is stored for the registry.
  replace: boolean
  // Why an image asked for it.
  why?: string
}

export const NEW_SIGN_IN: SignInTarget = { registry: "", user: "", replace: false }

// headOf is what stands above the form of a sign-in.
export const headOf = ({ registry, replace }: Pick<SignInTarget, "registry" | "replace">) => ({
  title: replace ? `Replace the sign-in to ${registryName(registry)}` : "Sign in to a registry",
  description: "Every pull and update check on this host uses it.",
})

export function signOutOf(registry: string): Review {
  const name = registryName(registry)
  return { action: SIGN_OUT, title: `Remove the sign-in to ${name}`, input: { registry }, done: `Sign-in to ${name} removed` }
}

// signedIn is what is told of a sign-in once its change went through. Only its output says
// whether the registry looked at the password.
export async function signedIn(changeId: string, { input, done }: Review): Promise<string> {
  const stored = `Sign-in to ${registryName(input.registry as string)} stored`
  try {
    const { state } = (await getChange(changeId)).output as { state: string }
    return state === "unchecked" ? `${stored}, not checked` : done
  } catch {
    return stored
  }
}
