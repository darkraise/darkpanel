import { readFileSync } from "node:fs"
import { expect, test } from "vitest"
import { ACTION_TITLES } from "./action-titles"

test("every action that changes something has a title, and none is told twice", () => {
  const { paths } = JSON.parse(readFileSync("../docs/api/openapi.json", "utf8")) as { paths: Record<string, unknown> }
  const changing = Object.keys(paths).flatMap((p) => /\/actions\/([^/]+)\/v\d+\/(?:apply|reveal)$/.exec(p)?.[1] ?? [])
  expect(changing.length).toBeGreaterThan(200)
  expect([...new Set(changing)].filter((a) => ACTION_TITLES[a] === undefined)).toEqual([])
  const titles = Object.values(ACTION_TITLES)
  expect(titles.filter((t, i) => titles.indexOf(t) !== i)).toEqual([])
  expect(titles.filter((t) => t === undefined || !/^[A-Z]/.test(t) || t.length > 60)).toEqual([])
})
