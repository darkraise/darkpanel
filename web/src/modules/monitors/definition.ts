import type { Host } from "@/api/types"
import { whole } from "@/lib/form"
import { formatDay } from "@/lib/format"
import { answerText } from "./monitors"
import { firstPlace } from "./places"
import type { Definition, Kind, Severity, TestResult } from "./types"

const NAME = /^[A-Za-z0-9][A-Za-z0-9 ._-]{0,63}$/
const NAME_RULE = "1 to 64 letters from A to Z, digits, spaces, dots, underscores or hyphens, starting with a letter or digit"

// What an address of each kind looks like.
export const EXAMPLES: Record<Kind, string> = {
  http: "https://shop.example.com/health",
  tcp: "db.example.com:5432",
  tls: "mail.example.com:465",
  ping: "192.168.1.1 or nas.lan",
}

interface Figure {
  label: string
  note: string
  // Empty for a setting that may be left out.
  standard: string
  min: number
  max: number
  rule: string
}

export const TIMING = {
  intervalSeconds: { label: "Interval", note: "Seconds from one check to the next.", standard: "60", min: 30, max: 3600, rule: "30 to 3600" },
  timeoutSeconds: { label: "Timeout", note: "Seconds until a check has failed.", standard: "10", min: 1, max: 30, rule: "1 to 30, and shorter than the interval" },
  downAfter: { label: "Down after", note: "Failed checks in a row.", standard: "3", min: 1, max: 10, rule: "1 to 10" },
  upAfter: { label: "Up after", note: "Passed checks in a row.", standard: "2", min: 1, max: 5, rule: "1 to 5" },
  certDays: {
    label: "Warn about the certificate", note: "Days before it ends. Empty: 15 % of its lifetime, 21 days at most.", standard: "", min: 1, max: 90, rule: "1 to 90",
  },
} satisfies Record<string, Figure>
export type TimingField = keyof typeof TIMING
export const TIMING_FIELDS = Object.keys(TIMING) as TimingField[]

// Draft is a monitor's settings as the form holds them.
export interface Draft extends Record<TimingField, string> {
  kind: Kind
  target: string
  // Null until one is typed: it is the host of the address then.
  name: string | null
  hostId: string
  placeId: string
  severity: Severity
  serverName: string
  expectStatus: string
  expectText: string
  follow: boolean
  accept: boolean
  // Whether the settings about a certificate are in sight. Once they are they stay,
  // or a field would go while somebody types in it.
  secure: boolean
}

const isSecure = ({ target, accept, certDays }: Pick<Draft, "target" | "accept" | "certDays">) => /^\s*https:/i.test(target) || accept || certDays !== ""

// edited is a draft after a change.
export function edited(draft: Draft, change: Partial<Draft>): Draft {
  const next = { ...draft, ...change }
  return { ...next, secure: next.secure || isSecure(next) }
}

// draftOf is the draft of a stored definition, or of a new monitor.
export function draftOf(d: Definition | undefined, hosts: Host[]): Draft {
  const figures = Object.fromEntries(TIMING_FIELDS.map((f) => [f, d?.[f] ? String(d[f]) : TIMING[f].standard])) as Record<TimingField, string>
  const target = d?.target ?? ""
  const accept = d?.acceptUntrusted === true
  return {
    ...figures,
    kind: d?.kind ?? "http",
    target,
    name: d?.name ?? null,
    hostId: d?.hostId ?? "",
    // A monitor whose host was deleted gets none by itself: another one may not
    // reach its target.
    placeId: d === undefined ? firstPlace(hosts) : (d.placeId ?? ""),
    severity: d?.severity ?? "critical",
    serverName: d?.serverName ?? "",
    expectStatus: d?.expectStatus ?? "200-299",
    expectText: d?.expectText ?? "",
    follow: d?.noRedirects !== true,
    accept,
    secure: isSecure({ target, accept, certDays: figures.certDays }),
  }
}

// hostOf is the host in an address, as it was typed.
function hostOf(address: string): string {
  const rest = address.replace(/^[a-z]+:\/\//i, "").replace(/[/?#].*$/, "")
  const bracketed = /^\[([^\]]*)/.exec(rest)?.[1]
  if (bracketed !== undefined) return bracketed
  // An IPv6 address without a port has several colons.
  const [host = "", ...ports] = rest.split(":")
  return ports.length > 1 ? rest : host
}

// nameIn is the name typed, or the one that the address gives.
export const nameIn = ({ name, target }: Draft) =>
  name ??
  hostOf(target.trim())
    .replace(/[^A-Za-z0-9 ._-]/g, "-")
    .replace(/^[^A-Za-z0-9]+/, "")
    .slice(0, 64)

// addressIn is the address typed, a name with other letters in the ASCII form that
// the DNS knows.
export function addressIn({ kind, target }: Draft): string {
  const typed = target.trim()
  if (!/\P{ASCII}/u.test(typed)) return typed
  const host = hostOf(typed)
  try {
    return kind === "http" ? new URL(typed).href : typed.replace(host, new URL(`http://${host}`).hostname)
  } catch {
    return typed
  }
}

// hasCertificate reports whether the settings about a certificate are for this
// monitor.
export const hasCertificate = ({ kind, secure }: Draft) => kind === "tls" || (kind === "http" && secure)

export const timingOf = (draft: Draft) => TIMING_FIELDS.filter((f) => f !== "certDays" || hasCertificate(draft))

type Typed = "target" | "name" | "placeId" | TimingField
type Problems = Partial<Record<Typed, string>>

// problemsOf names what cannot be sent. The controller checks everything else, and
// tells of all of it at once.
export function problemsOf(draft: Draft): Problems {
  const wrong = (f: TimingField) => (draft[f] !== "" || TIMING[f].standard !== "") && whole(draft[f], TIMING[f].min, TIMING[f].max) === null
  return {
    ...(draft.target.trim() === "" && { target: "Enter the address" }),
    ...(!NAME.test(nameIn(draft).trim()) && { name: nameIn(draft).trim() === "" ? "Enter a name" : NAME_RULE }),
    ...(draft.placeId === "" && { placeId: "Choose a host" }),
    ...Object.fromEntries(timingOf(draft).filter(wrong).map((f) => [f, TIMING[f].rule])),
  }
}

// mistakesOf are the problems of what was typed: what is still empty is no mistake.
export const mistakesOf = (draft: Draft) => Object.fromEntries(Object.entries(problemsOf(draft)).filter(([f]) => (draft[f as Typed] ?? "") !== "")) as Problems

// checkIn is the part of the definition that a test takes too.
export function checkIn(draft: Draft): Partial<Definition> {
  const { kind, serverName, expectStatus, expectText, follow, accept } = draft
  return {
    kind,
    target: addressIn(draft),
    timeoutSeconds: Number(draft.timeoutSeconds),
    ...(kind === "tls" && serverName.trim() !== "" && { serverName: serverName.trim() }),
    ...(kind === "http" && expectStatus.trim() !== "" && { expectStatus: expectStatus.trim() }),
    ...(kind === "http" && expectText !== "" && { expectText }),
    ...(kind === "http" && !follow && { noRedirects: true }),
    ...(hasCertificate(draft) && accept && { acceptUntrusted: true }),
  }
}

export function definitionIn(draft: Draft): Record<string, unknown> {
  const figures = timingOf(draft).flatMap((f) => (draft[f] === "" ? [] : [[f, Number(draft[f])]]))
  return {
    ...checkIn(draft),
    ...(Object.fromEntries(figures) as Record<string, number>),
    name: nameIn(draft).trim(),
    severity: draft.severity,
    ...(draft.hostId !== "" && { hostId: draft.hostId }),
    placeId: draft.placeId,
  }
}

// testedText is what the form says of its test.
export function testedText({ problem, results: [result] }: TestResult): string {
  if (problem !== "" || result === undefined) return `The test could not run: ${problem}.`
  if (!result.passed) return `Failed: ${result.detail}.`
  const passed = `Passed: ${answerText(result)}.`
  return result.certificateEnds === null ? passed : `${passed} The certificate ends on ${formatDay(result.certificateEnds, true)}.`
}
