import { expect, test } from "vitest"
import { isOlder } from "./versions"

test("versions are in the order of Semantic Versioning", () => {
  const order = ["0.9.9", "1.0.0-beta.2", "1.0.0-rc.2", "1.0.0-rc.12", "1.0.0-rc.12.1", "1.0.0", "1.0.1", "1.10.0"]
  for (const [i, a] of order.entries()) for (const [j, b] of order.entries()) expect(isOlder(a, b), `${a} < ${b}`).toBe(i < j)
  expect(isOlder("v1.0.0", "1.0.0+build.7")).toBe(false)
})
