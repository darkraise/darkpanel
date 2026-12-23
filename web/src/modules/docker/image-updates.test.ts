import { describe, expect, test } from "vitest"
import { imagesCurrent, imagesEvery, imagesNeverChecked } from "@/modules/m12-fixtures"
import { attemptWords, checkSummary, containerState, matches, newImages, projectStates, projectUpdate, updatable, updateOf, type ImageUpdates } from "./image-updates"

const every: ImageUpdates = imagesEvery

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
    expect(every.containers.filter((c) => containerState(every, c.name).retryAfter !== undefined).map((c) => c.name)).toEqual(["monitoring-prometheus-1"])
  })

  test("a container made from an image ID follows no tag", () => {
    const byId = { ...every, containers: [{ name: "old", ref: "", status: "" as const, update: false, updatable: false }] }
    expect(containerState(byId, "old").label).toBe("Pinned")
  })
})

describe("the state of a project's images", () => {
  const labels = (updates: ImageUpdates, name: string) => projectStates(updates, name).map((s) => s.label)

  test("tells an update, each reason once, or nothing", () => {
    expect(labels(every, "shop")).toEqual(["Update available"])
    expect(labels(every, "api")).toEqual(["Unknown: needs registry sign-in"])
    expect(labels(imagesCurrent, "shop")).toEqual([])
    const mixed = { ...every, references: every.references.map((r) => ({ ...r, projects: ["shop"], reason: r.status === "unknown" ? "unreachable" : r.reason })) }
    expect(labels(mixed, "shop")).toEqual(["Update available", "Unknown: unreachable"])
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
