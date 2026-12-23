// The rules for the name of a registry, which the form needs while one is typed. They are
// the agent's own (registryauth/reference.go): both are held to its testdata/names.json.

export const HUB = "docker.io"

// registryName is what a registry is called on the pages.
export const registryName = (registry: string) => (registry === HUB ? "Docker Hub" : registry)

// Those that are known to look at every password.
const STRICT = [HUB, "registry-1.docker.io", "registry.hub.docker.com", "ghcr.io", "quay.io", "registry.gitlab.com"]

// askSeconds is how long a registry may take to answer a sign-in. One that may take any
// password is asked about a made-up one as well.
export const askSeconds = (registry: string) => (STRICT.includes(registry) ? 15 : 30)

const AMAZON = [".amazonaws.com", ".amazonaws.com.cn", ".on.aws", "public.ecr.aws", "ecr-public.aws.com"]

export const ofAmazon = (registry: string) => AMAZON.some((end) => registry.replace(/:.*/, "").endsWith(end))

// What people type for a registry that has another name.
const WEB_ADDRESSES: Record<string, string | undefined> = {
  "github.com": "GitHub's registry is ghcr.io",
  "gitlab.com": "GitLab's registry is registry.gitlab.com",
  "docker.com": `Docker Hub is ${HUB}`,
}

const MAX_LENGTH = 253
const HOST = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$/

export type NamedRegistry = { registry: string; problem?: undefined } | { registry?: undefined; problem: string }

// normalizeRegistry is the registry that a person means by typed, or what is wrong with
// typed when it names none.
export function normalizeRegistry(typed: string): NamedRegistry {
  const address = typed.trim().toLowerCase().replace(/^https:\/\//, "").replace(/^http:\/\//, "").replace(/\/+$/, "")
  const slash = address.indexOf("/")
  let name = slash === -1 ? address : address.slice(0, slash)
  const path = slash === -1 ? "" : address.slice(slash + 1)
  // Images name these without the port that an address may have.
  const known = name.replace(/:443$/, "")
  if ((known === "hub.docker.com" && path === "") || (known === "index.docker.io" && (path === "" || path === "v1"))) return { registry: HUB }
  if (STRICT.includes(known)) name = known
  const other = WEB_ADDRESSES[known.replace(/^www\./, "")]
  if (other !== undefined) return { problem: other }
  if (path !== "") return { problem: "name the registry without a path, such as ghcr.io" }
  const [host = "", ...ports] = name.split(":")
  if (host !== "localhost" && ports.length === 0 && !host.includes(".")) return { problem: "a registry's name has a dot or a port, such as registry.example.com" }
  const port = ports.join(":")
  if (name.length > MAX_LENGTH || !HOST.test(host) || (ports.length > 0 && !(/^[1-9]\d{0,4}$/.test(port) && Number(port) <= 65535))) {
    return { problem: "a registry's name is a host with an optional port, such as registry.example.com:5000" }
  }
  return { registry: name }
}

const WELL_KNOWN = [HUB, "ghcr.io", "quay.io", "registry.gitlab.com", "gcr.io", "public.ecr.aws", "mcr.microsoft.com", "registry.k8s.io", "lscr.io", "codeberg.org"]

const hostOf = (registry: string) => registry.replace(/:.*/, "")

// wellKnown tells whether registry is one of them, or belongs to its owner as eu.gcr.io does.
export const wellKnown = (registry: string) => WELL_KNOWN.some((known) => `.${hostOf(registry)}`.endsWith(`.${known}`))

// oneLetterOff tells whether one letter more, less or other, or two neighbours swapped,
// make b of a.
function oneLetterOff(a: string, b: string): boolean {
  let i = 0
  while (i < a.length && a[i] === b[i]) i++
  const [restA, restB] = [a.slice(i), b.slice(i)]
  return (
    restA.slice(1) === restB.slice(1) ||
    restA.slice(1) === restB ||
    restA === restB.slice(1) ||
    (restA[0] === restB[1] && restA[1] === restB[0] && restA.slice(2) === restB.slice(2))
  )
}

const withoutEnding = (name: string) => name.replace(/\.[a-z]+$/, "")
const parts = (name: string) => `-${name.replaceAll(".", "-")}-`

// meantRegistry is the well-known registry that registry looks like, whose owner would get
// the password that was meant for the other: it is one letter away, ends otherwise, or holds
// the name as in ghcr.io.example and ghcr-io.example.
export function meantRegistry(registry: string): string | undefined {
  if (wellKnown(registry)) return undefined
  const host = hostOf(registry)
  return WELL_KNOWN.find((known) => oneLetterOff(host, known) || withoutEnding(registry) === withoutEnding(known) || parts(host).includes(parts(known)))
}
