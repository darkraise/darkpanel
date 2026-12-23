import { afterEach, describe, expect, test, vi } from "vitest"
import { imagesAskedAgain, imagesCurrent, imagesEvery, imagesNeverChecked, imagesRefused, m12Now } from "@/modules/m12-fixtures"
import { attemptWords, checkSummary, containerState, matches, newImages, projectStates, projectUpdate, updatable, updateOf, type ImageUpdates } from "./image-updates"

const every: ImageUpdates = imagesEvery

afterEach(() => {
  vi.useRealTimers()
})

describe("the state of a container's image", () => {
  test.each([
    ["shop-redis-1", "Current", "ok"],
    ["shop-web-1", "Update available", "info"],
    ["grafana", "Pinned", "off"],
    ["shop-worker-1", "Built locally", "off"],
    ["api-1", "Unknown: needs registry sign-in", "warn"],
    ["legacy-1", "Unknown: not found", "warn"],
    ["monitoring-prometheus-1", "Unknown: rate limited", "warn"],
    ["payroll-1", "Unknown: registry sign-in refused", "warn"],
    ["reports-1", "Unknown: registry sign-in lacks access", "warn"],
    ["tools-1", "Unknown: unreachable", "warn"],
    ["mailer-1", "Unknown: Docker cannot read the image", "warn"],
    ["cron-1", "Unknown: Docker cannot read the container", "warn"],
    ["started-since", "Not checked", "off"],
  ])("%s reads %s", (name, label, status) => {
    expect(containerState(every, name)).toMatchObject({ label, status })
  })

  test("only a rate limited one says when it is asked again", () => {
    expect(every.containers.filter((c) => containerState(every, c.name).again !== undefined).map((c) => c.name)).toEqual(["monitoring-prometheus-1"])
  })

  test("a container made from an image ID follows no tag", () => {
    const byId = { ...every, containers: [{ name: "old", ref: "", status: "" as const, update: false, updatable: false }] }
    expect(containerState(byId, "old").label).toBe("Pinned")
  })
})

describe("an image that its registry keeps back", () => {
  const states = (updates: ImageUpdates) => Object.fromEntries(updates.containers.map((c) => [c.name, containerState(updates, c.name)]))

  test("asks for the sign-in that may help, and says why and who chose the image", () => {
    const offers = Object.entries(states(imagesRefused)).flatMap(([name, { offer, or }]) => (offer === undefined ? [] : [[name, offer.registry, offer.words, offer.replace, offer.why, or]]))
    const orNone = "or there is no such image"
    const chosen = (stack: string) => `Whoever writes the repository of stack ${stack} chose this image and its registry.`
    expect(offers).toEqual([
      ["billing-web-1", "docker.io", "Replace the sign-in to Docker Hub", true, `The stored sign-in may not read acme/billing:2.1, or there is no such image. ${chosen("billing")}`, orNone],
      ["shop-payments-1", "registry.gitlab.com", "Sign in again to registry.gitlab.com", true, "registry.gitlab.com no longer accepts the stored sign-in.", undefined],
      ["shop-web-1", "ghcr.io", "Sign in to ghcr.io", false, `ghcr.io gives acme/shop-web:3.2 only to a signed-in account, or has no such image. ${chosen("shop")}`, undefined],
      ["shop-worker-1", "ghcr.io", "Sign in to ghcr.io", false, `ghcr.io gives acme/shop-worker:3.2 only to a signed-in account, or has no such image. ${chosen("shop")}`, undefined],
    ])
  })

  test("who chose an image is told by whose it is, and nobody did that of a database", () => {
    const why = (updates: ImageUpdates, name: string) => containerState(updates, name).offer?.why.replace(/.*, or (has|there is) no such image\.\s*/, "")
    expect(why(every, "api-1")).toBe("Whoever writes the Compose files of project api chose this image and its registry.")
    expect(why(every, "reports-1")).toBe("Whoever made container reports-1 chose this image and its registry.")
    const database = "darkpanel-db-shop-db"
    const kept = { ...every, references: every.references.map((r) => (r.projects.includes(database) ? { ...r, status: "unknown" as const, reason: "needs registry sign-in" } : r)), containers: every.containers.map((c) => (c.name === database ? { ...c, status: "unknown" as const } : c)) }
    expect(why(kept, database)).toBe("")
    expect(projectStates(kept, "api")[0]!.offer?.why).toContain("the Compose files of project api")
  })

  test.each([
    ["ghcr.io:443", "ghcr.io"],
    ["hub.docker.com", "docker.io"],
    ["registry.example.com:443", undefined],
  ])("one named under %s gets no offer of a sign-in that Docker would not find for it", (registry, stored) => {
    const named = { ...imagesRefused, references: imagesRefused.references.map((r) => (r.registry === "ghcr.io" ? { ...r, registry, ref: r.ref.replace("ghcr.io", registry) } : r)), containers: imagesRefused.containers.map((c) => ({ ...c, ref: c.ref.replace("ghcr.io", registry) })) }
    const { label, offer, or } = containerState(named, "shop-web-1")
    expect([label, offer?.registry, or]).toEqual(["Unknown: needs registry sign-in", ...(stored === undefined ? [registry, undefined] : [undefined, `no sign-in reaches it under this name: write ${stored} in place of ${registry}`])])
    expect(projectStates(named, "shop")[0]!.label).toBe(`${registry}: needs registry sign-in`)
  })

  test.each([-120, 0, 8 * 3600])("every image of a registry is asked about again after a sign-in there, whatever the browser's clock says (%i s)", (off) => {
    vi.useFakeTimers({ now: Date.parse(m12Now) + off * 1000, toFake: ["Date"] })
    const said = Object.entries(states(imagesAskedAgain)).flatMap(([name, { again }]) => (again === undefined ? [] : [[name, again]]))
    expect(said).toEqual([
      ["monitoring-prometheus-1", expect.stringMatching(/^Asked again at \d\d:\d\d$/)],
      ...["shop-status-1", "shop-web-1", "shop-worker-1"].map((name) => [name, "Checking again"]),
    ])
  })
})

describe("the state of a project's images", () => {
  const labels = (updates: ImageUpdates, name: string) => projectStates(updates, name).map((s) => s.label)

  test("tells an update, each reason once, or nothing", () => {
    expect(labels(every, "shop")).toEqual(["Update available"])
    expect(labels(every, "api")).toEqual(["ghcr.io: needs registry sign-in"])
    expect(labels(imagesCurrent, "shop")).toEqual([])
    const mixed = { ...every, references: every.references.map((r) => ({ ...r, projects: ["shop"], reason: r.status === "unknown" ? "unreachable" : r.reason })) }
    expect(labels(mixed, "shop")).toEqual(["Update available", "Unknown: unreachable"])
  })

  test("a project with images of two registries that keep them back names both", () => {
    expect(labels(imagesRefused, "shop")).toEqual(["ghcr.io: needs registry sign-in", "registry.gitlab.com: registry sign-in refused"])
    expect(labels(imagesRefused, "billing")).toEqual(["Docker Hub: registry sign-in lacks access"])
  })

  test("a project whose images no check saw is not called current", () => {
    expect(labels(imagesNeverChecked, "shop")).toEqual(["Not checked"])
  })

  test("a filter keeps what has its state", () => {
    const names = every.projects.map((p) => p.project)
    const kept = (filter: "all" | "update_available" | "unknown") => names.filter((n) => matches(filter, projectStates(every, n)))
    expect(kept("all")).toEqual(names)
    expect(kept("update_available")).toEqual(["darkpanel-db-shop-db", "shop"])
    expect(kept("unknown")).toEqual(["api", "monitoring"])
  })
})

test.each([
  ["shop", "stacks.stack.update", { name: "shop" }],
  ["darkpanel-db-shop-db", "databases.instance.update", { name: "shop-db" }],
  ["api", "docker.compose.update", { project: "api" }],
])("%s is updated by its owner's action, %s", (project, action, input) => {
  expect(updateOf(projectUpdate(every, project)!)).toMatchObject({ action, input, title: `Update project ${project}` })
})

test("an update names the services that get another image, and which", () => {
  const web = every.containers.find((c) => c.name === "shop-web-1")!
  const scaled = { ...every, containers: [...every.containers, { ...web, name: "shop-web-2" }, { ...web, name: "shop-new-1" }] }
  const running = [["shop-web-1", "web"], ["shop-web-2", "web"], ["shop-redis-1", "redis"]].map(([name, service]) => ({ name: name!, service }))
  const image = { ref: "nginx:1.27", digest: every.references[0]!.registryDigest!.slice(7, 19) }
  // One started since the containers were read stands by its own name.
  expect(newImages(scaled, "shop", running)).toEqual([{ service: "web", ...image }, { service: "shop-new-1", ...image }])
  const oneOff = { ...every, containers: every.containers.map((c) => ({ ...c, updatable: false })) }
  expect(newImages(oneOff, "shop", running)).toEqual([])
})

test("Darkpanel's own project names are updated by nobody", () => {
  const api = projectUpdate(every, "api")!
  expect([updatable(api), updatable({ ...api, project: "darkpanel" }), updatable(projectUpdate(every, "darkpanel-db-shop-db")!)]).toEqual([true, false, true])
})

test("a check's summary counts what it found", () => {
  expect(checkSummary(imagesCurrent)).toBe("No updates available")
  expect(checkSummary(every)).toBe("2 images have an update, 8 unknown")
  expect(checkSummary({ ...every, references: every.references.slice(0, 1) })).toBe("1 image has an update")
})

test.each(["started", "succeeded", "failed", "refused"])("an attempt that %s says so", (result) => {
  expect(attemptWords(result)[1]).toBe(`Last attempt ${result}`)
})
