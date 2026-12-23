import { getChange } from "@/api/client"
import type { Review } from "@/lib/reviews"
import type { Offer } from "./image-updates"
import { registryName, wellKnown } from "./registry-name"
import type { RegistrySignIn } from "./types"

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

// targetOf is what the form starts from when an image offers a sign-in, where stored is the
// one that the host has. The writer of a stack may have chosen the registry to get a password,
// so one that neither the host nor the public knows is left for the admin to name.
export function targetOf({ registry, replace, why }: Offer, stored?: Pick<RegistrySignIn, "user">): SignInTarget {
  if (!replace && stored === undefined && !wellKnown(registry)) return { ...NEW_SIGN_IN, why: `${why} Enter the registry below only if you know whose it is.` }
  return { registry, user: (replace && stored?.user) || "", replace, why }
}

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
