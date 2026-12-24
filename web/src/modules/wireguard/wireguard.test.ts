import { expect, test } from "vitest"
import { networks } from "./fixtures"
import type { NetworkDetails } from "./types"
import { deviceNotes, memberPill, networkPill, stepsOf } from "./wireguard"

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

test("a key that a host must not use, and each deleted rule, have their step", () => {
  expect(steps(networks.anotherKey)[1]).toMatchObject({ status: "error", line: expect.stringMatching(/^web-3 uses a key it must not use\. Next try at /) as string, said: "51821/udp is in use by dnsmasq", change: { label: "Try again" } })
  expect(steps(networks.ruleDeleted).map((s) => [s.line, s.change?.label, s.change?.review.action])).toEqual([
    ["The rule for 51820/udp was deleted on web-2.", "Put it back", "wireguard.host.sync"],
    ["The rule that lets hosts in was deleted on web-3.", "Put it back", "wireguard.host.sync"],
    ["The rule that lets devices in was deleted on web-3.", "Put it back", "wireguard.host.sync"],
  ])
})

test("only at a host that cannot be told a lost device is cut off by hand, and that says what else it ends", () => {
  const { network, members, devices } = networks.deviceStates
  const gone = devices.find((d) => d.state === "removed")!
  const hint = (state: (typeof members)[number]["state"], said: string) =>
    deviceNotes(network, { ...gone, hosts: [{ ...gone.hosts[0]!, hint: said }] }, members.map((m) => (m.host === "web-3" ? { ...m, state } : m)))[0]!.hint
  const byHand = ". To cut it off there by hand: systemctl disable --now darkpanel-wg-office. That takes web-3 out of the whole network until Darkpanel sets it up again."
  expect(hint("offline", "web-3 is offline")).toBe(`web-3 is offline${byHand}`)
  expect(hint("silent", "web-3 does not answer")).toBe(`web-3 does not answer${byHand}`)
  expect(hint("old", "The agent of web-3 is too old")).toBe(`The agent of web-3 is too old${byHand}`)
  expect(hint("working", "web-3 has not taken the last change yet")).toBe("web-3 has not taken the last change yet")
})
