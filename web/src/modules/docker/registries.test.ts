import { expect, test } from "vitest"
import { imagesLookAlike, imagesRefused, signInsDefault } from "@/modules/m12-fixtures"
import { containerState, type Offer } from "./image-updates"
import { targetOf } from "./registries"

const offerOf = (container: string, updates = imagesRefused) => containerState(updates, container).offer!
const stored = (registry: string) => signInsDefault.find((s) => s.registry === registry)

test("the form starts from the registry of an image only where the host or the public knows it", () => {
  const why = "why"
  const offer = (registry: string): Offer => ({ registry, words: "", replace: false, why })
  expect(targetOf(offer("ghcr.io"))).toEqual({ registry: "ghcr.io", user: "", replace: false, why })
  // Its sign-in is stored and cannot be read.
  const own = "registry.internal.example:5000"
  expect(targetOf(offer(own), stored(own))).toEqual({ registry: own, user: "", replace: false, why })
  const other = targetOf(offerOf("shop-web-1", imagesLookAlike))
  expect([other.registry, other.replace]).toEqual(["", false])
  expect(other.why).toMatch(/^ghcr\.io\.packages-cdn\.example gives acme\/shop-web:3\.2 only .* stack shop chose .* only if you know whose it is\.$/)
})

test("the form of a replacement starts from the user that is stored", () => {
  const gitlab = offerOf("shop-payments-1")
  expect(targetOf(gitlab, stored(gitlab.registry))).toMatchObject({ registry: "registry.gitlab.com", user: "gitlab+deploy-token-17", replace: true })
  // The sign-ins may not have been read yet.
  expect(targetOf(gitlab)).toMatchObject({ registry: "registry.gitlab.com", user: "", replace: true })
})
