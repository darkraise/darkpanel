import { expect, test } from "vitest"
import { networks } from "./fixtures"
import type { NetworkDetails } from "./types"
import { memberPill, networkPill, stepsOf } from "./wireguard"

const pill = ({ network, members }: NetworkDetails) => networkPill(network, members)
const steps = ({ network, members }: NetworkDetails) => stepsOf(network, members)

test("a network in which no host can reach another is not called connected", () => {
  expect(pill(networks.noAddress)).toEqual({ status: "warn", label: "No connection possible" })
  expect(pill(networks.connected)).toEqual({ status: "ok", label: "Connected" })
  expect(pill(networks.oneHost)).toEqual({ status: "ok", label: "Ready" })
})

test("a host that is connected and does not answer is not called offline, and says why", () => {
  const { members } = networks.silent
  expect(memberPill(members[1]!)).toEqual({ status: "warn", label: expect.stringMatching(/^No answer since /) as string })
  expect(pill(networks.silent)).toEqual({ status: "warn", label: "Waiting for web-2" })
  expect(steps(networks.silent)).toMatchObject([{ status: "warn", line: "web-2 is connected and does not answer.", said: members[1]!.detail, link: { label: "Open the host" } }])
})

test("a host whose part is undone again and again says so, with its next try", () => {
  expect(steps(networks.undone)).toMatchObject([{ status: "warn", line: expect.stringMatching(/^Something on web-2 undoes what Darkpanel sets up there\. Next try at /) as string, change: { label: "Try again" } }])
})
