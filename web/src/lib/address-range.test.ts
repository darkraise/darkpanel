import { expect, test } from "vitest"
import { addressRange } from "./address-range"

test.each([
  ["203.0.113.7", "203.0.113.7/32"],
  ["2001:DB8::7", "2001:DB8::7/128"],
  ["::1", "::1/128"],
  ["203.0.113.0/24", "203.0.113.0/24"],
  ["fc00::/7", "fc00::/7"],
  ["", ""],
  ["any", "any"],
  ["fe80::1%eth0", "fe80::1%eth0"],
  ["203.0.113", "203.0.113"],
])("%s becomes %s", (typed, range) => expect(addressRange(typed)).toBe(range))
